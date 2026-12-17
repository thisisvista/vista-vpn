package service

import (
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
)

const warpTestTimeout = 25 * time.Second

type warpTestResult struct {
	OK       bool   `json:"ok"`
	MS       int64  `json:"ms,omitempty"`
	IP       string `json:"ip,omitempty"`
	Colo     string `json:"colo,omitempty"`
	Country        string `json:"country,omitempty"`
	Network        string `json:"network,omitempty"`
	NetworkCountry string `json:"network_country,omitempty"`
	Error          string `json:"error,omitempty"`
}

// handleWarpTest checks the live WARP tunnel with a real HTTPS request to
// Cloudflare. It deliberately does not start a second Aether process: the
// test uses the same manager that currently carries the user's traffic.
func (s *dashboardServer) handleWarpTest(w http.ResponseWriter, r *http.Request) {
	engine := s.d.currentEngine()
	if engine == nil {
		writeError(w, http.StatusConflict, "WARP must be running before it can be tested")
		return
	}
	engine.warpMu.Lock()
	manager := engine.warpManager
	engine.warpMu.Unlock()
	if manager == nil || !manager.Running() || !manager.TunnelReady() {
		writeError(w, http.StatusConflict, "WARP tunnel is not ready yet")
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), warpTestTimeout)
	defer cancel()
	result := testWarp(ctx, manager.DialContext)
	if !result.OK {
		writeJSON(w, http.StatusOK, result)
		return
	}
	// Identify the physical network separately from the WARP exit. This is
	// display-only: the operator label and country are never persisted.
	if network, country, err := fetchCloudflareOperatorDisplay(ctx); err == nil {
		result.Network = network
		result.NetworkCountry = country
	}
	writeJSON(w, http.StatusOK, result)
}

// testWarp sends Cloudflare's trace request through the manager's SOCKS5
// route, then measures the best of three TCP connection times to 1.1.1.1.
func testWarp(ctx context.Context, dial func(context.Context, string, string) (net.Conn, error)) warpTestResult {
	client := &http.Client{
		Timeout: 18 * time.Second,
		Transport: &http.Transport{
			DialContext: dial,
			Proxy:       nil,
		},
	}
	defer client.CloseIdleConnections()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://www.cloudflare.com/cdn-cgi/trace", nil)
	if err != nil {
		return warpTestResult{Error: "Could not prepare the Cloudflare test."}
	}
	started := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		return warpTestResult{Error: "Cloudflare could not be reached through WARP."}
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 16*1024))
	if err != nil || resp.StatusCode != http.StatusOK {
		return warpTestResult{Error: "Cloudflare returned an invalid test response."}
	}

	result := parseWarpTrace(body)
	if !result.OK {
		return result
	}
	if ms := warpConnectDelay(ctx, dial); ms > 0 {
		result.MS = ms
	} else {
		result.MS = max(time.Since(started).Milliseconds(), 1)
	}
	return result
}

func parseWarpTrace(body []byte) warpTestResult {
	fields := make(map[string]string, 5)
	for _, line := range strings.Split(string(body), "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), "=")
		if ok {
			fields[key] = strings.TrimSpace(value)
		}
	}
	if fields["warp"] != "on" && fields["warp"] != "plus" {
		return warpTestResult{Error: "The request reached Cloudflare, but it was not identified as a WARP connection."}
	}
	ip := net.ParseIP(fields["ip"])
	if ip == nil {
		return warpTestResult{Error: "Cloudflare did not report a valid WARP exit address."}
	}
	country := strings.ToUpper(fields["loc"])
	if len(country) != 2 {
		country = ""
	}
	colo := fields["colo"]
	if len(colo) > 8 || strings.ContainsAny(colo, " \t\r\n") {
		colo = ""
	}
	return warpTestResult{
		OK: true, IP: ip.String(), Colo: colo, Country: country,
	}
}

func warpConnectDelay(ctx context.Context, dial func(context.Context, string, string) (net.Conn, error)) int64 {
	var best int64
	for range 3 {
		if ctx.Err() != nil {
			break
		}
		started := time.Now()
		conn, err := dial(ctx, "tcp", "1.1.1.1:443")
		if err != nil {
			continue
		}
		elapsed := max(time.Since(started).Milliseconds(), 1)
		_ = conn.Close()
		if best == 0 || elapsed < best {
			best = elapsed
		}
	}
	return best
}

