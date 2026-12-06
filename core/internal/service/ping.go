package service

import (
	"context"
	"errors"
	"fmt"
	"sort"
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
func (d *Daemon) PingAll(ctx context.Context, codes []string, fresh bool) ([]proxy.LocationPing, time.Time, error) {
	engine := d.currentEngine()
	if engine == nil {
		token, err := d.offPass(ctx)
		if err != nil {
			return nil, time.Time{}, err
		}
		results, at := d.measureLocations(ctx, token, codes, fresh)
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
	results, at := d.measureLocations(ctx, token, codes, fresh)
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
	// A slow or unreachable location is skipped briefly: retrying it on
	// every refresh only waits for another timeout and cannot make it faster.
	slowPingMS   = 210
	slowPingSkip = 10 * time.Minute
)

// measureLocations keeps the last useful result for slow locations, tests
// previously fast locations first, and clears skips after a network change.
func (d *Daemon) measureLocations(ctx context.Context, token string, codes []string, fresh bool) ([]proxy.LocationPing, time.Time) {
	d.pingMu.Lock()
	defer d.pingMu.Unlock()
	d.mu.Lock()
	countries := d.countries
	networkChangedAt := d.networkChangedAt
	d.mu.Unlock()
	if len(countries) == 0 {
		countries = d.refreshLocations(ctx, d.config())
	}
	targets := proxy.FilterTargets(proxy.PingTargets(countries), codes)
	now := time.Now()
	networkKey := fmt.Sprintf("%d:%d", d.networkChanges.Load(), networkChangedAt.UnixNano())
	if networkKey != d.pingSkipNetwork {
		d.pingSkip = nil
		d.pingSkipNetwork = networkKey
	}
	measure := make([]proxy.Candidate, 0, len(targets))
	for _, target := range targets {
		code := strings.ToUpper(target.CountryCode)
		if until, ok := d.pingSkip[code]; !fresh && ok && now.Before(until) {
			continue
		}
		measure = append(measure, target)
	}
	d.mu.Lock()
	lastMS := make(map[string]int64, len(d.pings))
	for _, result := range d.pings {
		if result.OK() {
			lastMS[strings.ToUpper(result.Code)] = result.PingMS
		}
	}
	d.mu.Unlock()
	sort.SliceStable(measure, func(i, j int) bool {
		a, aok := lastMS[strings.ToUpper(measure[i].CountryCode)]
		b, bok := lastMS[strings.ToUpper(measure[j].CountryCode)]
		if aok != bok {
			return aok
		}
		return aok && a < b
	})
	logx.Info("testing the real delay through the tunnel locations=%d skipped_slow=%d target=%s", len(measure), len(targets)-len(measure), proxy.PingTarget)
	results := proxy.PingLocations(ctx, measure, proxy.TunnelMeter(token))
	noneAnswered := true
	for _, result := range results {
		if result.OK() {
			noneAnswered = false
			break
		}
	}
	now = time.Now()
	if !noneAnswered {
		for _, result := range results {
			code := strings.ToUpper(result.Code)
			if !result.OK() || result.PingMS > slowPingMS {
				if d.pingSkip == nil {
					d.pingSkip = make(map[string]time.Time)
				}
				d.pingSkip[code] = now.Add(slowPingSkip)
			} else {
				delete(d.pingSkip, code)
			}
		}
	}
	d.mu.Lock()
	merged := proxy.MergePings(d.pings, results)
	d.pings, d.pingedAt = merged, now
	d.mu.Unlock()
	if len(measure) < len(targets) {
		asked := make(map[string]bool, len(targets))
		for _, target := range targets {
			asked[strings.ToUpper(target.CountryCode)] = true
		}
		measured := make(map[string]bool, len(results))
		for _, result := range results {
			measured[strings.ToUpper(result.Code)] = true
		}
		results = results[:0:0]
		for _, result := range merged {
			code := strings.ToUpper(result.Code)
			if asked[code] {
				result.Cached = !measured[code]
				results = append(results, result)
			}
		}
	}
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
		results, _ = d.measureLocations(ctx, token, nil, false)
	}
	best, ok := proxy.FastestLocation(results)
	if !ok {
		logx.Warn("no location answered the latency check; using the recommended location")
		return ""
	}
	logx.Info("fastest location selected country_code=%s ping_ms=%d", best.Code, best.PingMS)
	return best.Code
}
