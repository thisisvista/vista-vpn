package service

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/thisisvista/vista-vpn/core/internal/warp"
)

// ConnectionPathView is the data shown by the Android Connection Path panel.
// Network describes the physical network (the app is excluded from its own
// Android VPN); Warp is measured through Aether's own SOCKS5 route.
type ConnectionPathView struct {
	Network NetworkPathView `json:"network"`
	Warp    WarpPathView    `json:"warp"`
}

type NetworkPathView struct {
	IP          string `json:"ip,omitempty"`
	ASN         string `json:"asn,omitempty"`
	Name        string `json:"name,omitempty"`
	Country     string `json:"country,omitempty"`
	CountryCode string `json:"country_code,omitempty"`
	Error       string `json:"error,omitempty"`
}

type WarpPathView struct {
	Ready      bool   `json:"ready"`
	Active     bool   `json:"active"`
	IP         string `json:"ip,omitempty"`
	Colo       string `json:"colo,omitempty"`
	City       string `json:"city,omitempty"`
	Country    string `json:"country,omitempty"`
	LatencyMS  int64  `json:"latency_ms,omitempty"`
	Error      string `json:"error,omitempty"`
}

func (s *dashboardServer) handleConnectionPath(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	writeJSON(w, http.StatusOK, s.d.connectionPath(ctx))
}

func (d *Daemon) connectionPath(ctx context.Context) ConnectionPathView {
	out := ConnectionPathView{}
	networkCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	out.Network = lookupPhysicalNetwork(networkCtx)
	cancel()

	d.mu.Lock()
	engine := d.engine
	cfg := d.cfg
	d.mu.Unlock()
	status := d.warpStatus(cfg.Warp.Mode, engine)
	if status == nil {
		out.Warp.Error = "WARP is disabled"
		return out
	}
	out.Warp.Active = status.Active
	if engine == nil {
		out.Warp.Error = "WARP is not running"
		return out
	}
	engine.warpMu.Lock()
	manager := engine.warpManager
	engine.warpMu.Unlock()
	if manager == nil || !manager.Running() {
		out.Warp.Error = "WARP engine is not ready"
		return out
	}
	out.Warp.Ready = true
	warpCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	out.Warp = traceWarpPath(warpCtx, manager, out.Warp)
	return out
}

type ipAPINetwork struct {
	IP          string `json:"ip"`
	ASN         string `json:"asn"`
	Org         string `json:"org"`
	CountryName string `json:"country_name"`
	CountryCode string `json:"country_code"`
}

func lookupPhysicalNetwork(ctx context.Context) NetworkPathView {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://ipapi.co/json/", nil)
	if err != nil {
		return NetworkPathView{Error: err.Error()}
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "VistaVPN-ConnectionPath/1")
	client := &http.Client{Timeout: 4 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return NetworkPathView{Error: "Network provider lookup unavailable"}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return NetworkPathView{Error: fmt.Sprintf("Network provider lookup returned HTTP %d", resp.StatusCode)}
	}
	var info ipAPINetwork
	if err := json.NewDecoder(io.LimitReader(resp.Body, 32*1024)).Decode(&info); err != nil {
		return NetworkPathView{Error: "Network provider lookup returned invalid data"}
	}
	info.ASN = strings.TrimSpace(info.ASN)
	if info.ASN != "" && !strings.HasPrefix(strings.ToUpper(info.ASN), "AS") {
		info.ASN = "AS" + info.ASN
	}
	return NetworkPathView{
		IP: info.IP, ASN: info.ASN, Name: strings.TrimSpace(info.Org),
		Country: strings.TrimSpace(info.CountryName),
		CountryCode: strings.ToUpper(strings.TrimSpace(info.CountryCode)),
	}
}

func traceWarpPath(ctx context.Context, manager *warp.Manager, out WarpPathView) WarpPathView {
	client := &http.Client{Timeout: 8 * time.Second, Transport: &http.Transport{
		Proxy: nil,
		DialContext: manager.DialContext,
	}}
	defer client.CloseIdleConnections()
	start := time.Now()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://www.cloudflare.com/cdn-cgi/trace", nil)
	if err != nil {
		out.Error = err.Error()
		return out
	}
	resp, err := client.Do(req)
	if err != nil {
		out.Error = "WARP location test failed"
		return out
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		out.Error = fmt.Sprintf("Cloudflare trace returned HTTP %d", resp.StatusCode)
		return out
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 16*1024))
	if err != nil {
		out.Error = "Could not read WARP location response"
		return out
	}
	out.LatencyMS = max(time.Since(start).Milliseconds(), 1)
	for _, line := range strings.Split(string(body), "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), "=")
		if !ok {
			continue
		}
		switch key {
		case "ip":
			out.IP = value
		case "colo":
			out.Colo = strings.ToUpper(value)
			out.City = warpColoCity(out.Colo)
		case "loc":
			out.Country = strings.ToUpper(value)
		}
	}
	if out.Colo == "" && out.Country == "" {
		out.Error = "Cloudflare did not provide WARP location details"
	}
	return out
}

func warpColoCity(code string) string {
	cities := map[string]string{
		"AMS": "Amsterdam", "ARN": "Stockholm", "ATH": "Athens",
		"BCN": "Barcelona", "BER": "Berlin", "BOM": "Mumbai",
		"BRU": "Brussels", "CDG": "Paris", "CPH": "Copenhagen",
		"DFW": "Dallas", "DOH": "Doha", "DUB": "Dublin",
		"DXB": "Dubai", "FRA": "Frankfurt", "HEL": "Helsinki",
		"HKG": "Hong Kong", "IAD": "Ashburn", "ICN": "Seoul",
		"IST": "Istanbul", "LAX": "Los Angeles", "LHR": "London",
		"MAD": "Madrid", "MIA": "Miami", "MUC": "Munich",
		"NRT": "Tokyo", "ORD": "Chicago", "OSL": "Oslo",
		"PRG": "Prague", "SIN": "Singapore", "SJC": "San Jose",
		"SYD": "Sydney", "VIE": "Vienna", "WAW": "Warsaw",
		"ZRH": "Zurich",
	}
	return cities[code]
}

// Keep net imported here as a compile-time reminder that this probe is a
// TCP-only route through Aether; it must never fall back to a direct dial.
var _ net.Conn
