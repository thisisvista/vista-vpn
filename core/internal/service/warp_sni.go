package service

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"net"
	"strings"
	"time"

	"github.com/thisisvista/vista-vpn/core/internal/egress"
	"github.com/thisisvista/vista-vpn/core/internal/update"
	"github.com/thisisvista/vista-vpn/core/internal/warp"
)

const maxWarpSNICandidates = 10

// fetchWarpSNICandidates reads the ordered WARP SNI list from the release
// manifest directly, outside the VPN/WARP route.
func fetchWarpSNICandidates(ctx context.Context) []string {
	sources := []string{relayManifestURL, relayManifestMirror}
	if server := strings.TrimRight(os.Getenv(update.ServerEnv), "/"); server != "" {
		sources = []string{server + "/updates.json"}
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type answer struct {
		names []string
		err error
	}
	answers := make(chan answer, len(sources))
	for _, source := range sources {
		go func(url string) {
			names, err := readWarpSNICandidates(ctx, url)
			answers <- answer{names: names, err: err}
		}(source)
	}
	for range sources {
		select {
		case <-ctx.Done():
			return nil
		case result := <-answers:
			if result.err == nil && len(result.names) > 0 {
				cancel()
				return result.names
			}
		}
	}
	return nil
}

func readWarpSNICandidates(ctx context.Context, source string) ([]string, error) {
	client := &http.Client{Transport: &http.Transport{
		DialContext: egress.ClientDialer(0).DialContext,
		Proxy: nil,
	}, Timeout: relayProbeTimeout}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, source, nil)
	if err != nil { return nil, err }
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil { return nil, err }
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, errors.New("WARP update manifest returned " + resp.Status)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxRelayManifest+1))
	if err != nil { return nil, err }
	if len(body) > maxRelayManifest { return nil, errors.New("WARP update manifest is too large") }
	return parseWarpSNICandidates(body)
}

func parseWarpSNICandidates(body []byte) ([]string, error) {
	var manifest struct {
		Warp struct {
			SNI []string `json:"sni"`
		} `json:"warp"`
	}
	if err := json.Unmarshal(body, &manifest); err != nil { return nil, err }
	names := make([]string, 0, min(len(manifest.Warp.SNI), maxWarpSNICandidates))
	seen := make(map[string]bool)
	for _, name := range manifest.Warp.SNI {
		name = strings.ToLower(strings.TrimSpace(name))
		if !validWarpSNIHost(name) || seen[name] { continue }
		seen[name] = true
		names = append(names, name)
		if len(names) == maxWarpSNICandidates { break }
	}
	return names, nil
}

// enrichAutomaticWarpOptions loads operator memory and the release manifest
// concurrently. Either lookup may fail without preventing built-in SNI probing.
func (d *Daemon) enrichAutomaticWarpOptions(ctx context.Context, e *proxyEngine, options *warp.Options) {
	if options == nil || options.Way != "" { return }
	lookupCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	type operatorResult struct { key string }
	operatorCh := make(chan operatorResult, 1)
	sniCh := make(chan []string, 1)
	go func() {
		key := d.engineWarpOperatorKey(lookupCtx, e)
		operatorCh <- operatorResult{key: key}
	}()
	go func() { sniCh <- fetchWarpSNICandidates(lookupCtx) }()
	operatorDone, sniDone := false, false
	for !operatorDone || !sniDone {
		select {
		case <-lookupCtx.Done():
			operatorDone, sniDone = true, true
		case result := <-operatorCh:
			operatorDone = true
			if result.key != "" {
				options.OperatorKey = result.key
				options.PreferredSNI = d.rememberedOperatorSNI(result.key)
				if options.PreferredWay == "" {
					options.PreferredWay = d.rememberedOperatorWarpWay(result.key)
				}
				// Do not let a stale gateway remembered for this exact
				// network hide a working gateway learned on the same operator.
				options.PreferredGateways = mergePreferredWarpGateways(
					options.PreferredGateways,
					d.rememberedOperatorWarpGateways(result.key),
				)
				if options.PreferredProfile == "" || options.PreferredCarrier == "" {
					profile, carrier := d.rememberedOperatorWarpGatewayProfile(result.key)
					if options.PreferredProfile == "" { options.PreferredProfile = profile }
					if options.PreferredCarrier == "" { options.PreferredCarrier = carrier }
				}
			}
		case names := <-sniCh:
			sniDone = true
			options.SNICandidates = names
		}
	}
}

func validWarpSNIHost(name string) bool {
	if name == "" || len(name) > 253 || net.ParseIP(name) != nil {
		return false
	}
	for _, label := range strings.Split(strings.TrimSuffix(name, "."), ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, r := range label {
			if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-') {
				return false
			}
		}
	}
	return true
}
