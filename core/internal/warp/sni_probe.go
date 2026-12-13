package warp

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"

	utls "github.com/refraction-networking/utls"
)

const (
	automaticSNIProbeTimeout = 4 * time.Second
	automaticSNIDialTimeout  = 3 * time.Second
)

var automaticSNINames = []string{
	"android.chat.openai.com",
	"openai.com",
	"chatgpt.com",
	"grok.com",
	"nodejs.org",
	"hubspot.com",
}

// probeAutomaticSNI is replaceable in tests; production uses a Chrome-like
// TLS ClientHello, matching Arman's SNI probing behavior.
var probeAutomaticSNI = probeWarpSNIHandshake

func probeWarpSNIHandshake(ctx context.Context, gateway, name string) error {
	dialer := net.Dialer{Timeout: automaticSNIDialTimeout}
	raw, err := dialer.DialContext(ctx, "tcp", gateway)
	if err != nil {
		return err
	}
	defer raw.Close()

	if deadline, ok := ctx.Deadline(); ok {
		_ = raw.SetDeadline(deadline)
	}
	conn := utls.UClient(raw, &utls.Config{
		ServerName:         name,
		InsecureSkipVerify: true,
		NextProtos:         []string{"h2"},
	}, utls.HelloChrome_Auto)
	return conn.HandshakeContext(ctx)
}

// automaticSNIGateway selects the Cloudflare MASQUE gateway used for the
// preflight. A manually configured endpoint always takes precedence.
func automaticSNIGateway(options Options) string {
	if options.Endpoint != "" {
		return options.Endpoint
	}
	if options.IP == "v6" {
		return "[2606:4700:103::2]:443"
	}
	return "162.159.198.2:443"
}

// chooseAutomaticSNI probes candidates concurrently, but selects the first
// successful name in preference order. If no candidate completes a TLS
// handshake, Auto skips the SNI tactic and proceeds to its other methods.
func chooseAutomaticSNI(ctx context.Context, options Options) (string, error) {
	if options.SNI != "" {
		return options.SNI, nil
	}
	gateway := automaticSNIGateway(options)
	probeCtx, cancel := context.WithTimeout(ctx, automaticSNIProbeTimeout)
	defer cancel()

	// A remembered name belongs to this operator/network profile. Probe it
	// first and use it immediately when it still works; only fall back to the
	// built-in list when that remembered choice has stopped working.
	if validAutomaticSNI(options.PreferredSNI) {
		if err := probeAutomaticSNI(probeCtx, gateway, options.PreferredSNI); err == nil {
			return options.PreferredSNI, nil
		}
	}

	candidates := make([]string, 0, len(options.SNICandidates)+len(automaticSNINames)+1)
	seen := map[string]bool{}
	appendCandidate := func(name string) {
		name = strings.ToLower(strings.TrimSpace(name))
		if validAutomaticSNI(name) && !seen[name] {
			seen[name] = true
			candidates = append(candidates, name)
		}
	}
	appendCandidate(options.PreferredSNI)
	for _, name := range options.SNICandidates {
		appendCandidate(name)
	}
	for _, name := range automaticSNINames {
		appendCandidate(name)
	}

	type result struct {
		index int
		err   error
	}
	results := make(chan result, len(candidates))
	var wg sync.WaitGroup
	for i, name := range candidates {
		wg.Add(1)
		go func(index int, serverName string) {
			defer wg.Done()
			results <- result{index: index, err: probeAutomaticSNI(probeCtx, gateway, serverName)}
		}(i, name)
	}
	go func() {
		wg.Wait()
		close(results)
	}()

	success := make([]bool, len(candidates))
	for {
		select {
		case <-probeCtx.Done():
			for i, ok := range success {
				if ok {
					return candidates[i], nil
				}
			}
			return "", fmt.Errorf("automatic SNI probe timed out for %s: %w", gateway, probeCtx.Err())
		case r, ok := <-results:
			if !ok {
				for i, passed := range success {
					if passed {
						return candidates[i], nil
					}
				}
				return "", errors.New("no automatic WARP SNI hostname completed a TLS handshake")
			}
			success[r.index] = r.err == nil
		}
	}
}

// validAutomaticSNI is kept small and strict: these are built-in DNS names,
// not user-provided URLs, ports, or comma-separated lists.
func validAutomaticSNI(name string) bool {
	name = strings.TrimSpace(name)
	return name != "" && !strings.ContainsAny(name, " ,/\\:\t\r\n\x00") && len(name) <= 253
}
