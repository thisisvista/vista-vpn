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
	maxAutomaticSNICandidates = 12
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

// probeWarpSNIHandshake reports whether the TCP gateway answered separately
// from whether the TLS ClientHello carrying this SNI passed its filter.
func probeWarpSNIHandshake(ctx context.Context, gateway, name string) (bool, error) {
	dialer := net.Dialer{Timeout: automaticSNIDialTimeout}
	raw, err := dialer.DialContext(ctx, "tcp", gateway)
	if err != nil {
		return false, err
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
	return true, conn.HandshakeContext(ctx)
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

// chooseAutomaticSNI follows Arman's ordered preflight: probe all names at
// once, prefer the earliest successful name, and give earlier probes another
// 1.5 seconds when a later name succeeds first. If the gateway itself did not
// answer, keep the first name so Aether can scan other gateways with it.
func chooseAutomaticSNI(ctx context.Context, options Options) (string, error) {
	if options.SNI != "" {
		return options.SNI, nil
	}
	candidates := make([]string, 0, len(options.SNICandidates)+len(automaticSNINames)+1)
	seen := map[string]bool{}
	appendCandidate := func(name string) {
		name = strings.ToLower(strings.TrimSpace(name))
		if len(candidates) < maxAutomaticSNICandidates && validAutomaticSNI(name) && !seen[name] {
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
	if len(candidates) == 0 {
		return "", errors.New("no automatic WARP SNI candidates are available")
	}

	gateway := automaticSNIGateway(options)
	probeCtx, cancel := context.WithTimeout(ctx, automaticSNIProbeTimeout)
	defer cancel()
	type result struct {
		index   int
		reached bool
		err     error
	}
	results := make(chan result, len(candidates))
	var probes sync.WaitGroup
	for i, name := range candidates {
		probes.Add(1)
		go func(index int, serverName string) {
			defer probes.Done()
			reached, err := probeAutomaticSNI(probeCtx, gateway, serverName)
			results <- result{index: index, reached: reached, err: err}
		}(i, name)
	}
	// Do not let probe goroutines outlive this selection. In particular,
	// tests replace probeAutomaticSNI between cases, so every probe must have
	// observed cancellation and exited before this function returns.
	defer func() {
		cancel()
		probes.Wait()
	}()

	known := make([]bool, len(candidates))
	success := make([]bool, len(candidates))
	reached := false
	completed := 0
	var preferTimer *time.Timer
	var prefer <-chan time.Time
	defer func() {
		if preferTimer != nil {
			preferTimer.Stop()
		}
	}()
	best := func() string {
		for i, ok := range success {
			if ok {
				return candidates[i]
			}
		}
		return ""
	}
	for completed < len(candidates) {
		select {
		case <-probeCtx.Done():
			if name := best(); name != "" {
				return name, nil
			}
			if reached {
				return "", fmt.Errorf("no automatic WARP SNI hostname completed a TLS handshake through %s: %w", gateway, probeCtx.Err())
			}
			return candidates[0], nil
		case r := <-results:
			completed++
			known[r.index] = true
			success[r.index] = r.err == nil
			reached = reached || r.reached

			// Return immediately when every earlier candidate is known and
			// the first successful one in preference order is established.
			for i := range candidates {
				if !known[i] {
					break
				}
				if success[i] {
					return candidates[i], nil
				}
			}
			if r.err == nil && prefer == nil {
				preferTimer = time.NewTimer(1500 * time.Millisecond)
				prefer = preferTimer.C
			}
		case <-prefer:
			if name := best(); name != "" {
				return name, nil
			}
			prefer = nil
		}
	}
	if name := best(); name != "" {
		return name, nil
	}
	if reached {
		return "", fmt.Errorf("no automatic WARP SNI hostname completed a TLS handshake through %s", gateway)
	}
	return candidates[0], nil
}

// validAutomaticSNI is kept small and strict: these are built-in DNS names,
// not user-provided URLs, ports, or comma-separated lists.
func validAutomaticSNI(name string) bool {
	name = strings.TrimSpace(name)
	return name != "" && !strings.ContainsAny(name, " ,/\\:\t\r\n\x00") && len(name) <= 253
}
