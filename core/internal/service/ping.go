package service

import (
	"context"
	"errors"
	"net"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/thisisvista/vista-vpn/core/internal/logx"
	"github.com/thisisvista/vista-vpn/core/internal/proxy"
)

const (
	// pingReuseAge is how long a measurement is reused when the "fastest"
	// location is chosen at an engine start.
	pingReuseAge = 30 * time.Minute
)

// errPingNeedsProxy reports a latency measurement without a running proxy.
var errPingNeedsProxy = errors.New("start the proxy first: latency is measured through the tunnel with the active account's proxy pass")

// PingAll measures the current server list through the running proxy's
// pass and keeps the result for the dashboard and the terminal screen.
// codes limits the measurement to those country codes; empty measures
// every location. Without a running proxy (the phone app turned it off)
// it measures with a pass of its own (offPass).
func (d *Daemon) PingAll(ctx context.Context, codes []string) ([]proxy.LocationPing, time.Time, error) {
	engine := d.currentEngine()
	if engine == nil {
		token, err := d.offPass(ctx)
		if err != nil {
			return nil, time.Time{}, err
		}
		results, at := d.measureLocations(ctx, token, codes)
		return results, at, nil
	}
	// A real-delay test wakes a sleeping proxy and keeps it awake.
	controller, release, err := d.useController(engine, wakeForPing)
	if err != nil {
		return nil, time.Time{}, err
	}
	defer release()
	token := controller.CurrentToken()
	if token == "" {
		return nil, time.Time{}, errPingNeedsProxy
	}
	results, at := d.measureLocations(ctx, token, codes)
	return results, at, nil
}

// offPassMargin is how long before its expiry a kept pass is replaced.
const offPassMargin = 2 * time.Minute

// offPass returns a pass for measurements while the proxy is off: the kept
// one while it is valid, else a new one from the account pool.
func (d *Daemon) offPass(ctx context.Context) (string, error) {
	d.pingMu.Lock()
	defer d.pingMu.Unlock()
	if p := d.pingPass; p != nil && time.Until(p.ExpiresAt()) > offPassMargin {
		return p.RawToken, nil
	}
	if d.mgr.Len() == 0 {
		return "", errNoAccounts
	}
	ctx, cancel := context.WithTimeout(ctx, proxy.PassRenewTimeout)
	defer cancel()
	_, pass, err := d.pool.AcquirePass(ctx, d.config().Network.GuardianEndpoint)
	if err != nil {
		return "", err
	}
	d.pingPass = pass
	return pass.RawToken, nil
}

// measureLocations measures the given locations (all when codes is
// empty) and merges the results into the kept measurement, so testing one
// tab keeps the other locations' earlier values.
const (
	slowPingMS   = 210
	slowPingSkip = 10 * time.Minute
)

// pingRouteIsWarp reports the route actually carrying proxy traffic, not the
// user's preferred WARP mode. A prewarmed but unused WARP sidecar is direct.
func (d *Daemon) pingRouteIsWarp() bool {
	engine := d.currentEngine()
	if engine == nil {
		return false
	}
	controller := engine.currentController()
	if controller == nil || !controller.UsesScopedUpstream() {
		return false
	}
	engine.warpMu.Lock()
	manager := engine.warpManager
	engine.warpMu.Unlock()
	return manager != nil && manager.Running()
}

// pingNetworkKey changes when Android reports a different network or when
// the active traffic route changes between direct and WARP.
func pingNetworkKey(networkChanges uint64, changedAt time.Time, warpActive bool) string {
	return strconv.FormatUint(networkChanges, 10) + ":" +
		strconv.FormatInt(changedAt.UnixNano(), 10) + ":warp=" +
		strconv.FormatBool(warpActive)
}

func (d *Daemon) pingNetworkKey() string {
	d.mu.Lock()
	changedAt := d.networkChangedAt
	d.mu.Unlock()
	return pingNetworkKey(d.networkChanges.Load(), changedAt, d.pingRouteIsWarp())
}

func shouldSkipPing(now, until time.Time) bool {
	return !until.IsZero() && now.Before(until)
}

// updatePingSkips caches slow and failed locations only when at least one
// location answered. If none answer, the network/path may be temporarily
// broken, so the next request must be allowed to retry all locations.
func updatePingSkips(skip map[string]time.Time, results []proxy.LocationPing, now time.Time) {
	answered := false
	for _, result := range results {
		if result.OK() {
			answered = true
			break
		}
	}
	if !answered {
		return
	}
	for _, result := range results {
		code := strings.ToUpper(result.Code)
		if !result.OK() || result.PingMS > slowPingMS {
			skip[code] = now.Add(slowPingSkip)
		} else {
			delete(skip, code)
		}
	}
}

func (d *Daemon) measureLocations(ctx context.Context, token string, codes []string) ([]proxy.LocationPing, time.Time) {
	d.pingMu.Lock()
	defer d.pingMu.Unlock()
	d.mu.Lock()
	countries := d.countries
	d.mu.Unlock()
	if len(countries) == 0 {
		countries = d.refreshLocations(d.config())
	}
	targets := proxy.FilterTargets(proxy.PingTargets(countries), codes)
	key := d.pingNetworkKey()
	if key != d.pingSkipNetwork {
		d.pingSkip = make(map[string]time.Time)
		d.pingSkipNetwork = key
	}
	if d.pingSkip == nil {
		d.pingSkip = make(map[string]time.Time)
	}
	now := time.Now()
	measure := make([]proxy.Candidate, 0, len(targets))
	for _, target := range targets {
		if until := d.pingSkip[strings.ToUpper(target.CountryCode)]; !shouldSkipPing(now, until) {
			measure = append(measure, target)
		}
	}
	// Reuse the last values for locations temporarily skipped by the cache.
	if len(measure) == 0 {
		d.mu.Lock()
		cached := append([]proxy.LocationPing(nil), d.pings...)
		at := d.pingedAt
		d.mu.Unlock()
		return selectPingTargets(cached, targets), at
	}
	var scopedDialer func(context.Context, string, string) (net.Conn, error)
	if engine := d.currentEngine(); engine != nil {
		// Measure through WARP only when the running controller is actually
		// using its scoped upstream. A prewarmed fallback sidecar is not the
		// active route and must not silently change the measurement path.
		controller := engine.currentController()
		if controller != nil && controller.UsesScopedUpstream() {
			engine.warpMu.Lock()
			manager, ready := engine.warpManager, engine.warpStartDone
			engine.warpMu.Unlock()
			if (manager == nil || !manager.Running()) && ready != nil {
				select {
				case <-ready:
				case <-ctx.Done():
				}
				engine.warpMu.Lock()
				manager = engine.warpManager
				engine.warpMu.Unlock()
			}
			if manager != nil && manager.Running() {
				scopedDialer = manager.DialContext
				logx.Info("measuring location latency through the active WARP route")
			} else {
				// Never measure directly when the proxy controller has already
				// selected WARP; that would rank locations on the wrong path.
				scopedDialer = func(context.Context, string, string) (net.Conn, error) {
					return nil, errors.New("active WARP route is unavailable")
				}
				logx.Warn("the active WARP route is not ready for location latency measurement")
			}
		}
	}
	logx.Info("testing the real delay through the tunnel locations=%d skipped_slow_or_failed=%d target=%s", len(measure), len(targets)-len(measure), proxy.PingTarget)
	results := proxy.PingLocations(ctx, measure, proxy.TunnelMeter(token, scopedDialer))
	now = time.Now()
	updatePingSkips(d.pingSkip, results, now)
	d.mu.Lock()
	d.pings, d.pingedAt = proxy.MergePings(d.pings, results), now
	merged := append([]proxy.LocationPing(nil), d.pings...)
	d.mu.Unlock()
	results = selectPingTargets(merged, targets)
	reachable := 0
	for _, r := range results {
		if r.OK() {
			reachable++
		}
	}
	if reachable > 0 {
		logx.Info("location latency measured locations=%d reachable=%d fastest=%s ping_ms=%d", len(results), reachable, results[0].Code, results[0].PingMS)
	} else {
		logx.Warn("location latency measured; no location answered locations=%d", len(results))
	}
	return results, now
}

// selectPingTargets keeps only the requested locations in the server-list set.
func selectPingTargets(pings []proxy.LocationPing, targets []proxy.Candidate) []proxy.LocationPing {
	wanted := make(map[string]bool, len(targets))
	for _, target := range targets {
		wanted[strings.ToUpper(target.CountryCode)] = true
	}
	selected := make([]proxy.LocationPing, 0, len(wanted))
	for _, ping := range pings {
		if wanted[strings.ToUpper(ping.Code)] {
			selected = append(selected, ping)
		}
	}
	sort.SliceStable(selected, func(i, j int) bool {
		if selected[i].OK() != selected[j].OK() {
			return selected[i].OK()
		}
		if selected[i].OK() && selected[i].PingMS != selected[j].PingMS {
			return selected[i].PingMS < selected[j].PingMS
		}
		return selected[i].Name < selected[j].Name
	})
	return selected
}

// lastPings returns the most recent measurement, if any.
func (d *Daemon) lastPings() ([]proxy.LocationPing, time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]proxy.LocationPing(nil), d.pings...), d.pingedAt
}

// resolveFastestCountry returns the country code to use for
// proxy.country = "fastest": from a recent measurement, or measured now
// with token. It returns "" (the recommended location) when nothing could
// be measured.
func (d *Daemon) resolveFastestCountry(ctx context.Context, token string) string {
	results, at := d.lastPings()
	if time.Since(at) > pingReuseAge {
		results, _ = d.measureLocations(ctx, token, nil)
	}
	best, ok := proxy.FastestLocation(results)
	if !ok {
		logx.Warn("no location answered the latency check; using the recommended location")
		return ""
	}
	logx.Info("fastest location selected country_code=%s ping_ms=%d", best.Code, best.PingMS)
	return best.Code
}
