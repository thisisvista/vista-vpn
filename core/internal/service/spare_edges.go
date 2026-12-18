package service

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/thisisvista/vista-vpn/core/internal/logx"
	"github.com/thisisvista/vista-vpn/core/internal/proxy"
	"github.com/thisisvista/vista-vpn/core/internal/resolver"
	"github.com/thisisvista/vista-vpn/core/internal/securefile"
)

type savedEdges struct {
	ScannedAt time.Time         `json:"scanned_at"`
	Edges     []proxy.EdgeResult `json:"edges"`
}

type savedEdgeNetworks struct {
	Version  int                   `json:"version"`
	Networks map[string]savedEdges `json:"networks"`
}

type edgeScan struct {
	mu      sync.Mutex
	running bool
	lastAt  time.Time
}

const edgeScanSpacing = 10 * time.Minute

func (d *Daemon) savedEdgesForCurrentNetwork() savedEdges {
	key := d.currentNetworkIdentity()
	if key == "" {
		return savedEdges{Edges: []proxy.EdgeResult{}}
	}
	raw, err := os.ReadFile(d.paths.Edges)
	if err != nil {
		return savedEdges{Edges: []proxy.EdgeResult{}}
	}
	var saved savedEdgeNetworks
	if json.Unmarshal(raw, &saved) != nil || saved.Version != 1 || saved.Networks == nil {
		return savedEdges{Edges: []proxy.EdgeResult{}}
	}
	entry := saved.Networks[key]
	if entry.Edges == nil {
		entry.Edges = []proxy.EdgeResult{}
	}
	return entry
}

func (d *Daemon) loadSpareEdgesForCurrentNetwork() {
	entry := d.savedEdgesForCurrentNetwork()
	proxy.SetSpareEdges(edgeIPs(entry.Edges))
	if len(entry.Edges) > 0 {
		logx.Info("loaded verified spare edges for this network count=%d", len(entry.Edges))
	}
}

func edgeIPs(edges []proxy.EdgeResult) []string {
	ips := make([]string, 0, len(edges))
	for _, edge := range edges {
		ips = append(ips, edge.IP)
	}
	return ips
}

// spareEdgesNeeded runs after the recommended server's own address fails.
// Discovery is bounded, rate-limited, and never blocks the connection attempt.
func (d *Daemon) spareEdgesNeeded(exhausted bool) {
	if !exhausted && len(d.savedEdgesForCurrentNetwork().Edges) > 0 {
		return
	}
	d.edgeScan.mu.Lock()
	if d.edgeScan.running || time.Since(d.edgeScan.lastAt) < edgeScanSpacing {
		d.edgeScan.mu.Unlock()
		return
	}
	d.edgeScan.running, d.edgeScan.lastAt = true, time.Now()
	d.edgeScan.mu.Unlock()
	defer func() {
		d.edgeScan.mu.Lock()
		d.edgeScan.running = false
		d.edgeScan.mu.Unlock()
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := d.scanSpareEdges(ctx); err != nil {
		logx.Debug("spare edge discovery failed: %s", logx.Err(err))
	}
}

func (d *Daemon) scanSpareEdges(ctx context.Context) error {
	// Bind this scan to the network on which it began. A network switch
	// during DNS resolution or probing must not cache old results for the
	// newly connected network.
	networkIdentity := d.currentNetworkIdentity()
	d.mu.Lock()
	countries := d.countries
	d.mu.Unlock()
	if len(countries) == 0 {
		countries = d.refreshLocations(d.config())
	}
	var server string
	var otherNames []string
	for _, candidate := range proxy.ConnectCandidates(countries) {
		u, err := proxy.NormalizeURL(candidate.Addr)
		if err != nil {
			continue
		}
		if candidate.IsRecommended() && server == "" {
			server = u.Host
		}
		otherNames = append(otherNames, u.Hostname())
	}
	if server == "" {
		return errors.New("recommended Mozilla server is unavailable")
	}
	excluded := resolveEdgeNames(ctx, otherNames)
	pool := proxy.EdgeCandidates(proxy.SpareEdgeCandidates(), excluded)
	sample := proxy.EdgeSample(pool, 32)
	started := time.Now()
	answered := proxy.ScanEdges(ctx, server, sample, 8)
	if len(answered) == 0 {
		logx.Warn("spare edge discovery found no verified addresses tried=%d elapsed=%s", len(sample), time.Since(started).Round(100*time.Millisecond))
		return nil
	}
	entry := savedEdges{ScannedAt: time.Now(), Edges: answered}
	applied, err := d.applySpareEdgesForNetwork(networkIdentity, entry)
	if err != nil {
		logx.Warn("saving verified spare edges failed: %s", logx.Err(err))
		return nil
	}
	if !applied {
		logx.Info("discarded spare edge scan because the network changed before results could be applied")
		return nil
	}
	logx.Info("spare edge discovery completed found=%d tried=%d fastest=%s latency=%dms elapsed=%s",
		len(answered), len(sample), answered[0].IP, answered[0].MS, time.Since(started).Round(100*time.Millisecond))
	return nil
}

func (d *Daemon) applySpareEdgesForNetwork(identity string, entry savedEdges) (bool, error) {
	d.networkIdentityMu.Lock()
	defer d.networkIdentityMu.Unlock()
	if d.networkIdentity != identity {
		return false, nil
	}
	if identity != "" {
		if err := d.saveSpareEdgesForNetwork(entry, identity); err != nil {
			return false, err
		}
	}
	proxy.SetSpareEdges(edgeIPs(entry.Edges))
	return true, nil
}

func (d *Daemon) saveSpareEdges(entry savedEdges) error {
	key := d.currentNetworkIdentity()
	if key == "" {
		return nil
	}
	return d.saveSpareEdgesForNetwork(entry, key)
}

func (d *Daemon) saveSpareEdgesForNetwork(entry savedEdges, key string) error {
	saved := savedEdgeNetworks{Version: 1, Networks: make(map[string]savedEdges)}
	if raw, err := os.ReadFile(d.paths.Edges); err == nil {
		var old savedEdgeNetworks
		if json.Unmarshal(raw, &old) == nil && old.Version == 1 && old.Networks != nil {
			saved.Networks = old.Networks
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	saved.Networks[key] = entry
	// Keep the most recently scanned eight network profiles.
	if len(saved.Networks) > 8 {
		type item struct { key string; at time.Time }
		items := make([]item, 0, len(saved.Networks))
		for k, v := range saved.Networks { items = append(items, item{k, v.ScannedAt}) }
		for len(items) > 8 {
			oldest := 0
			for i := 1; i < len(items); i++ { if items[i].at.Before(items[oldest].at) { oldest = i } }
			delete(saved.Networks, items[oldest].key)
			items = append(items[:oldest], items[oldest+1:]...)
		}
	}
	raw, err := json.Marshal(saved)
	if err != nil { return err }
	return securefile.WritePrivate(d.paths.Edges, raw)
}

// handleEdges returns the verified spare edges saved for the current network.
// The result is deliberately network-scoped: addresses discovered on another
// Wi-Fi or mobile network are never presented as usable for this connection.
func (s *dashboardServer) handleEdges(w http.ResponseWriter, r *http.Request) {
	entry := s.d.savedEdgesForCurrentNetwork()
	writeJSON(w, http.StatusOK, entry)
}

func resolveEdgeNames(ctx context.Context, names []string) []netip.Addr {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	var mu sync.Mutex
	var wg sync.WaitGroup
	var out []netip.Addr
	seen := make(map[string]bool)
	for _, raw := range names {
		name := strings.ToLower(strings.TrimSpace(raw))
		if name == "" || seen[name] { continue }
		seen[name] = true
		if a, err := netip.ParseAddr(name); err == nil {
			out = append(out, a)
			continue
		}
		wg.Add(1)
		go func(host string) {
			defer wg.Done()
			addrs, err := resolver.LookupNetIPBoth(ctx, host)
			if err != nil { return }
			mu.Lock()
			out = append(out, addrs...)
			mu.Unlock()
		}(name)
	}
	wg.Wait()
	return out
}
