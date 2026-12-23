package service

import (
	"context"
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/thisisvista/vista-vpn/core/internal/config"
	"github.com/thisisvista/vista-vpn/core/internal/logx"
	"github.com/thisisvista/vista-vpn/core/internal/netstate"
	"github.com/thisisvista/vista-vpn/core/internal/proxy"
	"github.com/thisisvista/vista-vpn/core/internal/warp"
)

const (
	// pingReuseAge is how long a measurement is reused when the "fastest"
	// location is chosen at an engine start.
	pingReuseAge = 30 * time.Minute

	// Slow locations are not useful candidates for Fastest and are expensive
	// to time out repeatedly. Automatic tests keep their last result briefly.
	slowPingMS   = int64(210)
	slowPingSkip = 10 * time.Minute
	pingGiveUp = 8
)

// PingProgress receives the measured order and each location as it completes.
type PingProgress struct {
	Start  func(codes []string)
	Update func(proxy.LocationPing)
}

// errPingNeedsProxy reports a latency measurement without a running proxy.
var errPingNeedsProxy = errors.New("start the proxy first: latency is measured through the tunnel with the active account's proxy pass")

// errPingWarpOnly mirrors Arman: WARP-only mode has no Mozilla location to measure.
var errPingWarpOnly = errors.New("through WARP alone no Mozilla location is used, so none is measured")

// PingAll measures the current server list through the running proxy's
// pass and keeps the result for the dashboard and the terminal screen.
// codes limits the measurement to those country codes; empty measures
// every location. fresh bypasses the short slow-location cache.
// PingAll preserves the batch API for explicit desktop tests; those are fresh.
func (d *Daemon) PingAll(ctx context.Context, codes []string) ([]proxy.LocationPing, time.Time, error) {
	return d.PingAllWithProgress(ctx, codes, true, PingProgress{})
}

// PingAllWithProgress optionally reports individual results to a streaming client.
func (d *Daemon) PingAllWithProgress(ctx context.Context, codes []string, fresh bool, progress PingProgress) ([]proxy.LocationPing, time.Time, error) {
	engine := d.currentEngine()
	cfg := d.config()
	warpMode := cfg.Warp.Mode
	warpChosen := d.warpAvailable() && d.warpChosen.Load()
	if !d.warpAvailable() || (cfg.Network.UpstreamProxyInUse() != "" && warpMode != config.WarpModeOnly) {
		warpMode = config.WarpModeOff
	}
	if pingIsWarpOnly(warpMode, warpChosen, engine != nil && engine.warpOnly) {
		return nil, time.Time{}, errPingWarpOnly
	}
	if engine == nil {
		token, err := d.offPass(ctx)
		if err != nil {
			return nil, time.Time{}, err
		}
		results, at := d.measureOff(ctx, token, codes, fresh, progress)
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
	dialer, _, err := d.pingWarpDialer(engine)
	if err != nil {
		return nil, time.Time{}, err
	}
	giveUpAfter := 0
	if dialer == nil && engine.cfg.Warp.Mode == config.WarpModeFallback {
		giveUpAfter = pingGiveUp
	}
	results, at := d.measureLocations(ctx, token, codes, fresh, progress, dialer, giveUpAfter)
	results, at = d.retryPingThroughWarp(ctx, engine, token, codes, fresh, progress, results, at, dialer != nil)
	return results, at, nil
}

// retryPingThroughWarp matches Arman's second measurement attempt: when
// Direct cannot reach any Mozilla location, Automatic brings up Aether and
// retries the list through its scoped tunnel. A prewarmed tunnel is not
// treated as the active route until this explicit second pass.
func (d *Daemon) retryPingThroughWarp(ctx context.Context, engine *proxyEngine, token string, codes []string, fresh bool, progress PingProgress, direct []proxy.LocationPing, directAt time.Time, alreadyWarp bool) ([]proxy.LocationPing, time.Time) {
	if engine == nil || alreadyWarp || engine.warpOnly || engine.cfg.Warp.Mode != config.WarpModeFallback || pingHasAnswer(direct) {
		return direct, directAt
	}
	logx.Info("no location answered directly; preparing a WARP latency retry")
	ready := d.prewarmWarp(engine)
	waitCtx, cancel := context.WithTimeout(ctx, 45*time.Second)
	defer cancel()
	if err := d.waitWarpPrewarm(waitCtx, engine, ready); err != nil {
		logx.Warn("WARP latency retry unavailable: %s", logx.Err(err))
		return direct, directAt
	}
	engine.warpMu.Lock()
	manager := engine.warpManager
	engine.warpMu.Unlock()
	if manager == nil || !manager.Running() || !manager.TunnelReady() {
		logx.Warn("WARP latency retry skipped because its tunnel is not ready")
		return direct, directAt
	}
	logx.Info("retrying location latency through WARP")
	return d.measureLocations(ctx, token, codes, fresh, progress, manager.DialContext, 0)
}

func pingHasAnswer(results []proxy.LocationPing) bool {
	for _, result := range results {
		if result.OK() {
			return true
		}
	}
	return false
}

// pingIsWarpOnly reports modes where Mozilla locations are not part of
// the active route, including the temporary Servers-page WARP selection.
func pingIsWarpOnly(mode string, temporarilyChosen, engineOnly bool) bool {
	return mode == config.WarpModeOnly || temporarilyChosen || engineOnly
}

// measureOff mirrors Arman's off-proxy measurement policy: try the
// physical route first, stop early when it is clearly filtered, and retry
// through a temporary Aether tunnel when Automatic has no Direct answer.
// A network with a recent WARP-required history starts with WARP instead.
func (d *Daemon) measureOff(ctx context.Context, token string, codes []string, fresh bool, progress PingProgress) ([]proxy.LocationPing, time.Time) {
	cfg := d.config()
	if !d.warpAllowed(cfg) || (cfg.Warp.Mode != config.WarpModeFallback && cfg.Warp.Mode != config.WarpModeAlways) {
		return d.measureLocations(ctx, token, codes, fresh, progress, nil, 0)
	}
	available := d.warpAllowed(cfg)
	operatorKey := ""
	// Always means WARP first. In Automatic, only a network-specific recent
	// WARP requirement skips the Direct probe; operator history is looked up
	// after a failed Direct round so a successful Direct ping is not delayed
	// by an external ASN metadata request.
	if cfg.Warp.Mode == config.WarpModeAlways || d.networkNeedsWarp() {
		key, _, err := d.cachedNetworkOperator(ctx)
		if err != nil {
			logx.Debug("WARP ping: operator memory lookup unavailable: %s", logx.Err(err))
		} else {
			operatorKey = key
		}
		if shouldTryOffPingWarp(cfg.Warp.Mode, d.networkNeedsWarp() || d.operatorNeedsWarp(operatorKey), false, available) {
			if results, at, ok := d.measureOffViaWarp(ctx, cfg, operatorKey, token, codes, fresh, progress); ok {
				return results, at
			}
		}
	}
	direct, at := d.measureLocations(ctx, token, codes, fresh, progress, nil, pingGiveUp)
	if ctx.Err() != nil || pingHasAnswer(direct) {
		return direct, at
	}
	if !shouldTryOffPingWarp(cfg.Warp.Mode, false, true, available) {
		return direct, at
	}
	if operatorKey == "" {
		key, _, err := d.cachedNetworkOperator(ctx)
		if err != nil {
			logx.Debug("WARP ping: operator memory lookup unavailable: %s", logx.Err(err))
		} else {
			operatorKey = key
		}
	}
	if results, warpAt, ok := d.measureOffViaWarp(ctx, cfg, operatorKey, token, codes, fresh, progress); ok {
		return results, warpAt
	}
	return direct, at
}

// canStartOffWarpPing is checked while warpProcessMu is held. A Ping that
// observed engine=nil before Connect must not start a sidecar after the
// supervisor has published the new engine.
func (d *Daemon) canStartOffWarpPing() bool {
	return d.isOff() && d.currentEngine() == nil
}

func shouldTryOffPingWarp(mode string, rememberedNeed, directFailed, aetherAvailable bool) bool {
	if !aetherAvailable {
		return false
	}
	switch mode {
	case config.WarpModeAlways:
		return true
	case config.WarpModeFallback:
		return rememberedNeed || directFailed
	default:
		return false
	}
}

// measureOffViaWarp starts a short-lived WARP manager for an off-proxy ping.
// It does not create a Mozilla proxy engine or change the app's connected
// state. The sidecar is stopped as soon as the measurement finishes.
func (d *Daemon) measureOffViaWarp(ctx context.Context, cfg config.Config, operatorKey, token string, codes []string, fresh bool, progress PingProgress) ([]proxy.LocationPing, time.Time, bool) {
	// Serialize the temporary sidecar with the supervisor's off -> on
	// transition. The caller may have observed engine=nil just before Connect
	// published the new engine; recheck after taking the lock.
	d.warpProcessMu.Lock()
	defer d.warpProcessMu.Unlock()
	ctx, cancelPing := context.WithCancel(ctx)
	d.offWarpPingMu.Lock()
	d.offWarpPingCancel = cancelPing
	d.offWarpPingMu.Unlock()
	defer func() {
		cancelPing()
		d.offWarpPingMu.Lock()
		d.offWarpPingCancel = nil
		d.offWarpPingMu.Unlock()
	}()
	if ctx.Err() != nil || !d.warpAllowed(cfg) || !d.canStartOffWarpPing() {
		return nil, time.Time{}, false
	}
	// A background registration can outlive the Mozilla session that started
	// it. Cancel and join that helper before another Aether process touches the
	// same identity/config files.
	d.stopWarpProvision()
	// The five-minute idle hold may still own the normal Aether manager while
	// the VPN is off. Do not start a second process against the same private
	// data directory (identity and gateway/config files). Ask the supervisor
	// to drop that sidecar and wait until ownership has been released.
	if d.idleWarpHeld.Load() {
		logx.Info("WARP ping: releasing the idle WARP sidecar before temporary ping")
		d.restartDropIdleWarp.Store(true)
		d.RequestRestart()
		ticker := time.NewTicker(50 * time.Millisecond)
		defer ticker.Stop()
		for d.idleWarpHeld.Load() {
			select {
			case <-ctx.Done():
				return nil, time.Time{}, false
			case <-d.stop:
				return nil, time.Time{}, false
			case <-ticker.C:
			}
		}
	}
	// Connect may have arrived while the idle sidecar was being released.
	// Recheck under warpProcessMu before registering or starting a temporary
	// Aether process.
	if !d.canStartOffWarpPing() {
		return nil, time.Time{}, false
	}
	upstreamURL, err := aetherUpstreamURL(cfg.Network)
	if err != nil {
		logx.Warn("WARP latency retry cannot use the configured upstream: %s", logx.Err(err))
		return nil, time.Time{}, false
	}
	dir := filepath.Join(d.paths.Dir, "warp")
	registerCtx, registerCancel := context.WithTimeout(ctx, warpProvisionTimeout)
	_, err = warp.RegisterWithFallback(registerCtx, d.aetherBinaryPath, dir, upstreamURL)
	registerCancel()
	if err != nil {
		logx.Warn("WARP latency retry could not prepare its MASQUE identity: %s", logx.Err(err))
		return nil, time.Time{}, false
	}
	manager := warp.New(d.aetherBinaryPath, dir)
	manager.SetNetworkAvailable(netstate.Connected())
	options := warpOptions(cfg.Warp, upstreamURL)
	options.StartupTimeout = 45 * time.Second
	options.OperatorKey = operatorKey
	if options.Way == "" {
		options.PreferredWay = d.rememberedCurrentNetworkWarpWay()
		if options.PreferredWay == "" {
			options.PreferredWay = d.rememberedOperatorWarpWay(operatorKey)
		}
		options.PreferredGateways = mergePreferredWarpGateways(
			d.rememberedCurrentNetworkWarpGateways(),
			d.rememberedOperatorWarpGateways(operatorKey),
		)
		options.PreferredProfile, options.PreferredCarrier = d.rememberedCurrentNetworkWarpGatewayProfile()
		if options.PreferredProfile == "" && options.PreferredCarrier == "" {
			options.PreferredProfile, options.PreferredCarrier = d.rememberedOperatorWarpGatewayProfile(operatorKey)
		}
		if options.SNI == "" {
			options.PreferredSNI = d.rememberedOperatorSNI(operatorKey)
		}
	}
	options.OnGatewayCheck = func(answered, silent []string) {
		d.recordCurrentNetworkWarpGatewayCheck(answered, silent)
		d.recordOperatorWarpGatewayCheck(options.OperatorKey, answered, silent)
	}
	options.OnReady = func(way string, info warp.Info) {
		d.rememberCurrentNetworkWarpSession(way, info, options.Way == "")
		if options.OperatorKey != "" {
			if options.SNI == "" {
				d.rememberOperatorSNI(options.OperatorKey, info.SNI)
			}
			d.rememberOperatorWarpSession(options.OperatorKey, way, info, options.Way == "")
		}
	}
	if _, err := manager.Start(ctx, options); err != nil {
		logx.Warn("WARP latency retry could not establish a tunnel: %s", logx.Err(err))
		return nil, time.Time{}, false
	}
	defer func() {
		if err := manager.Stop(); err != nil {
			logx.Warn("stopping temporary WARP latency tunnel failed: %s", logx.Err(err))
		}
	}()
	if !manager.Running() || !manager.TunnelReady() {
		return nil, time.Time{}, false
	}
	logx.Info("retrying off-proxy location latency through WARP")
	results, at := d.measureLocations(ctx, token, codes, fresh, progress, manager.DialContext, 0)
	return results, at, true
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

// pingNetworkKey changes whenever Android reports a different physical
// network. The generation fallback also works on platforms without a
// stable Android network fingerprint.
func (d *Daemon) pingNetworkKey() string {
	d.networkIdentityMu.RLock()
	identity := strings.TrimSpace(d.networkIdentity)
	d.networkIdentityMu.RUnlock()
	if identity != "" {
		return identity
	}
	return fmt.Sprintf("generation:%d", d.networkChanges.Load())
}

// pingRouteKey keeps Direct and WARP measurements separate on the same
// physical network, so a slow Direct result cannot suppress a WARP probe.
func pingRouteKey(networkKey string, viaWarp bool) string {
	if viaWarp {
		return networkKey + " via WARP"
	}
	return networkKey
}

// pingWarpDialer returns Aether's scoped dialer only when the active
// upstream actually uses WARP. A merely prewarmed tunnel must not change
// the measured route. If the selected WARP route has gone down, fail rather
// than silently reporting a Direct measurement as a WARP measurement.
func (d *Daemon) pingWarpDialer(engine *proxyEngine) (func(context.Context, string, string) (net.Conn, error), bool, error) {
	if engine == nil {
		return nil, false, nil
	}
	controller := engine.currentController()
	usingWarp := false
	if controller != nil {
		// Once a controller exists, its actual route is authoritative. A
		// prewarm or Guardian retry must not relabel a Direct controller.
		usingWarp = controller.UsesScopedUpstream()
	} else if engine.warpAttempted.Load() {
		engine.warpMu.Lock()
		manager := engine.warpManager
		engine.warpMu.Unlock()
		// Manager.Start holds its internal mutex for the entire readiness
		// window. TunnelReady is atomic, so a Ping during startup must not
		// block behind Running() for up to the full WARP startup timeout.
		usingWarp = manager != nil && manager.TunnelReady()
	}
	if !usingWarp {
		return nil, false, nil
	}
	engine.warpMu.Lock()
	manager := engine.warpManager
	engine.warpMu.Unlock()
	if manager == nil || !manager.TunnelReady() {
		return nil, true, errors.New("the active WARP route is not ready for latency measurement")
	}
	return manager.DialContext, true, nil
}

// currentPingNetworkKey includes the actual upstream route, not just the
// physical network. Direct and WARP latency caches must never be mixed.
func (d *Daemon) currentPingNetworkKey() string {
	engine := d.currentEngine()
	_, viaWarp, _ := d.pingWarpDialer(engine)
	return pingRouteKey(d.pingNetworkKey(), viaWarp)
}

// pingSkipActive reports whether an automatic run should keep a prior result.
func pingSkipActive(fresh bool, now, until time.Time, found bool) bool {
	return !fresh && found && now.Before(until)
}

// measureLocations measures the given locations (all when codes is empty).
// Automatic runs skip recently slow/unanswered locations; a manual fresh run
// tests every location. The old values remain visible and are marked Cached.
func (d *Daemon) measureLocations(ctx context.Context, token string, codes []string, fresh bool, progress PingProgress, scopedDialer func(context.Context, string, string) (net.Conn, error), giveUpAfter int) ([]proxy.LocationPing, time.Time) {
	d.pingMu.Lock()
	defer d.pingMu.Unlock()

	d.mu.Lock()
	countries := d.countries
	d.mu.Unlock()
	if len(countries) == 0 {
		countries = d.refreshLocations(d.config())
	}
	targets := proxy.FilterTargets(proxy.PingTargets(countries), codes)



	networkKey := pingRouteKey(d.pingNetworkKey(), scopedDialer != nil)
	if networkKey != d.pingSkipNetwork {
		d.pingSkip = nil
		d.pingSkipNetwork = networkKey
	}
	now := time.Now()
	measure := make([]proxy.Candidate, 0, len(targets))
	for _, target := range targets {
		code := strings.ToUpper(target.CountryCode)
		if !fresh && d.pingSkip != nil {
			if until, ok := d.pingSkip[code]; pingSkipActive(fresh, now, until, ok) {
				continue
			}
		}
		measure = append(measure, target)
	}

	// Start with the locations that were quickest last time, so useful
	// results arrive earlier and Fastest gets a fresh low-latency candidate.
	d.mu.Lock()
	lastMS := make(map[string]int64, len(d.pings))
	for _, p := range d.pings {
		if p.OK() {
			lastMS[strings.ToUpper(p.Code)] = p.PingMS
		}
	}
	d.mu.Unlock()
	sort.SliceStable(measure, func(i, j int) bool {
		a, aok := lastMS[strings.ToUpper(measure[i].CountryCode)]
		b, bok := lastMS[strings.ToUpper(measure[j].CountryCode)]
		if aok != bok {
			return aok
		}
		if aok && a != b {
			return a < b
		}
		return measure[i].CountryName < measure[j].CountryName
	})
	if progress.Start != nil {
		order := make([]string, len(measure))
		for i, target := range measure {
			order[i] = strings.ToUpper(target.CountryCode)
		}
		progress.Start(order)
	}
	route := "Direct"
	if scopedDialer != nil {
		route = "WARP"
	}
	logx.Info("testing the real delay through %s locations=%d skipped_slow=%d target=%s", route, len(measure), len(targets)-len(measure), proxy.PingTarget)
	measured := proxy.PingLocationsWithRun(ctx, measure, proxy.PingRun{
		Meter:       proxy.TunnelMeter(token, scopedDialer),
		OnUpdate:    progress.Update,
		GiveUpAfter: giveUpAfter,
	})
	now = time.Now()

	// A completely unanswered round means the network itself may be blocking
	// the probes. Do not penalize every location in that case.
	anyAnswered := false
	for _, p := range measured {
		if p.OK() {
			anyAnswered = true
			break
		}
	}
	if anyAnswered {
		if d.pingSkip == nil {
			d.pingSkip = make(map[string]time.Time)
		}
		for _, p := range measured {
			code := strings.ToUpper(p.Code)
			if !p.OK() || p.PingMS > slowPingMS {
				d.pingSkip[code] = now.Add(slowPingSkip)
			} else {
				delete(d.pingSkip, code)
			}
		}
	}

	d.mu.Lock()
	merged := proxy.MergePings(d.pings, measured)
	d.pings, d.pingedAt = merged, now
	d.pingedViaWarp = scopedDialer != nil
	d.mu.Unlock()

	// Return only the locations requested by this run, preserving old
	// measurements for skipped countries and explicitly marking them cached.
	asked := make(map[string]bool, len(targets))
	for _, target := range targets {
		asked[strings.ToUpper(target.CountryCode)] = true
	}
	measuredCodes := make(map[string]bool, len(measured))
	for _, p := range measured {
		measuredCodes[strings.ToUpper(p.Code)] = true
	}
	results := make([]proxy.LocationPing, 0, len(targets))
	for _, p := range merged {
		code := strings.ToUpper(p.Code)
		if asked[code] {
			p.Cached = !measuredCodes[code]
			results = append(results, p)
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

// pingsViaWarp reports whether the most recent measurement used WARP.
func (d *Daemon) pingsViaWarp() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.pingedViaWarp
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
	routeKey := d.currentPingNetworkKey()
	d.pingMu.Lock()
	sameRoute := d.pingSkipNetwork == routeKey
	d.pingMu.Unlock()
	if time.Since(at) > pingReuseAge || !sameRoute {
		engine := d.currentEngine()
		dialer, _, routeErr := d.pingWarpDialer(engine)
		if routeErr != nil {
			logx.Warn("cannot measure the active WARP route: %s", logx.Err(routeErr))
			return ""
		}
		giveUpAfter := 0
		if dialer == nil && d.config().Warp.Mode == config.WarpModeFallback {
			giveUpAfter = pingGiveUp
		}
		var measuredAt time.Time
		results, measuredAt = d.measureLocations(ctx, token, nil, false, PingProgress{}, dialer, giveUpAfter)
		results, _ = d.retryPingThroughWarp(ctx, engine, token, nil, false, PingProgress{}, results, measuredAt, dialer != nil)
	}
	best, ok := proxy.FastestLocation(results)
	if !ok {
		logx.Warn("no location answered the latency check; using the recommended location")
		return ""
	}
	logx.Info("fastest location selected country_code=%s ping_ms=%d", best.Code, best.PingMS)
	return best.Code
}


// cancelOffWarpPing stops a temporary off-proxy WARP measurement before the
// supervisor starts a regular connection engine. The manager's deferred Stop
// runs before warpProcessMu is released.
func (d *Daemon) cancelOffWarpPing() {
	d.offWarpPingMu.Lock()
	cancel := d.offWarpPingCancel
	d.offWarpPingMu.Unlock()
	if cancel != nil {
		cancel()
	}
}
