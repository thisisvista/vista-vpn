package service

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"path/filepath"
	"time"

	"github.com/thisisvista/vista-vpn/core/internal/config"
	"github.com/thisisvista/vista-vpn/core/internal/guardian"
	"github.com/thisisvista/vista-vpn/core/internal/logx"
	"github.com/thisisvista/vista-vpn/core/internal/netstate"
	"github.com/thisisvista/vista-vpn/core/internal/proxy"
	"github.com/thisisvista/vista-vpn/core/internal/tun"
	"github.com/thisisvista/vista-vpn/core/internal/warp"
)

// WarpStatus is a sanitized view of the optional WARP sidecar. It never
// includes endpoint credentials, identity paths, or raw engine logs.
type WarpStatus struct {
	Mode     string   `json:"mode"`
	State    string   `json:"state"`
	Ready    bool     `json:"ready"`
	Active   bool     `json:"active"`
	SNI      string   `json:"sni,omitempty"`
	SNINames []string `json:"sni_names,omitempty"`
	Gateway  string   `json:"gateway,omitempty"`
	Exit    string `json:"exit,omitempty"`
	Colo    string `json:"colo,omitempty"`
	Latency string `json:"latency,omitempty"`
}

func warpStatusState(ready, starting, active bool, startErr error) string {
	switch {
	case active:
		return "active"
	case startErr != nil:
		return "error"
	case starting:
		return "starting"
	case ready:
		return "ready"
	default:
		return "idle"
	}
}

// warpStatus snapshots the sidecar state without exposing private details.
func (d *Daemon) warpStatus(mode string, engine *proxyEngine) *WarpStatus {
	if d.warpChosen.Load() || (engine != nil && engine.warpOnly) {
		mode = config.WarpModeOnly
	}
	if mode == "" || mode == config.WarpModeOff {
		return nil
	}
	if engine == nil {
		return &WarpStatus{Mode: mode, State: "idle"}
	}
	engine.warpMu.Lock()
	manager := engine.warpManager
	startErr := engine.warpStartErr
	starting := false
	sniNames := append([]string(nil), engine.warpSNICandidates...)
	if engine.warpStartDone != nil {
		select {
		case <-engine.warpStartDone:
		default:
			starting = true
		}
	}
	engine.warpMu.Unlock()
	running := manager != nil && manager.Running()
	ready := manager != nil && manager.TunnelReady()
	usingScoped := false
	if controller := engine.currentController(); controller != nil {
		usingScoped = controller.UsesScopedUpstream()
	}
	active := running && usingScoped
	if usingScoped && !running && startErr == nil {
		startErr = errors.New("WARP route selected while the engine is not running")
	}
	state := warpStatusState(ready, starting, active && ready, startErr)
	if usingScoped && running && !ready && startErr == nil {
		state = "connecting"
	}
	status := &WarpStatus{
		Mode: mode, State: state,
		Ready: ready, Active: active, SNINames: sniNames,
	}
	if manager != nil {
		info := manager.Info()
		status.SNI = info.SNI
		status.Gateway, status.Exit = info.Gateway, info.Exit
		status.Colo, status.Latency = info.Colo, info.Latency
	}
	return status
}

// beginWarpStartup exposes the active startup cancellation to SetOn(false).
// The context is tied to the supervisor's parent and is also cancelled directly
// by an explicit Disconnect, even while Aether is scanning or provisioning.
func (d *Daemon) beginWarpStartup(e *proxyEngine, parent context.Context) (context.Context, func()) {
	ctx, cancel := context.WithCancel(parent)
	done := make(chan struct{})
	e.warpMu.Lock()
	e.warpStartCancel = cancel
	e.warpStartDone = done
	e.warpMu.Unlock()
	d.mu.Lock()
	d.warpStartupCancel = cancel
	d.warpStartupDone = done
	d.mu.Unlock()
	return ctx, func() {
		cancel()
		d.mu.Lock()
		if d.warpStartupDone == done {
			d.warpStartupCancel = nil
			d.warpStartupDone = nil
		}
		d.mu.Unlock()
		e.warpMu.Lock()
		if e.warpStartDone == done {
			e.warpStartCancel = nil
			e.warpStartDone = nil
		}
		e.warpMu.Unlock()
		close(done)
	}
}

func warpOnlyNeedsReset(running, tunnelReady bool) bool {
	return running && !tunnelReady
}

// shouldRetestWarpAfterReady mirrors Arman's warpReady policy: WARP-only
// always needs a fresh test after a network rebind; a scoped WARP fallback
// needs one only when the last connection test failed.
func shouldRetestWarpAfterReady(warpOnly, usingScopedUpstream, hasLastTest, lastTestOK bool) bool {
	if warpOnly {
		return true
	}
	return usingScopedUpstream && hasLastTest && !lastTestOK
}

// warpReady runs after every successful Aether startup, including supervisor
// restarts after a physical-network change. Only retest when this engine still
// owns the active WARP route; a background prewarm must not trigger a test.
func (d *Daemon) warpReady(e *proxyEngine) {
	if e == nil || d.currentEngine() != e {
		return
	}
	controller := e.currentController()
	if controller == nil {
		return
	}
	usingScoped := controller.UsesScopedUpstream()
	d.mu.Lock()
	hasLastTest := d.lastTest != nil
	lastTestOK := hasLastTest && d.lastTest.OK
	d.mu.Unlock()
	if !shouldRetestWarpAfterReady(e.warpOnly, usingScoped, hasLastTest, lastTestOK) {
		return
	}
	go d.autoTest(e, "WARP connected")
}

// connectWarpOnly starts Aether and creates a controller whose TCP sessions
// dial destinations through WARP directly. UDP is routed separately by the
// RoutedOpener through Aether's SOCKS5 UDP association. No Mozilla pass is used.
func (d *Daemon) connectWarpOnly(ctx context.Context, e *proxyEngine) (*proxy.Controller, error) {
	e.warpAttempted.Store(true)
	if d.aetherBinaryPath == "" {
		return nil, errors.New("WARP-only mode requires the packaged Aether engine")
	}
	// Match Arman's warpOnly: the explicit WARP-only route bypasses the
	// user's Mozilla upstream proxy and sends TCP/UDP directly through Aether.
	upstreamURL := ""

	e.idle.mu.Lock()
	stopped := e.idle.stopped
	e.idle.mu.Unlock()
	if stopped {
		return nil, errors.New("cannot start WARP-only mode after the proxy engine stopped")
	}
	e.warpMu.Lock()
	if e.warpManager == nil {
		e.warpManager = warp.New(d.aetherBinaryPath, filepath.Join(d.paths.Dir, "warp"))
	}
	manager := e.warpManager
	e.warpMu.Unlock()
	// Never hold warpMu while scanning gateways or waiting for Aether. An
	// explicit Disconnect must be able to cancel the connect context without
	// waiting for this potentially long startup operation.
	manager.SetNetworkAvailable(netstate.Connected())
	wasRunning := manager.Running()
	if warpOnlyNeedsReset(wasRunning, manager.TunnelReady()) {
		// Match Arman's connectWarpOnly: a live Aether process without a
		// ready MASQUE tunnel is stale, not a process to wait on indefinitely.
		// Stop it before starting a fresh WARP-only session.
		logx.Warn("WARP-only engine is running without a ready tunnel; restarting the stale session")
		if err := manager.Stop(); err != nil && !errors.Is(err, warp.ErrNotRunning) {
			return nil, fmt.Errorf("stopping stale WARP-only engine: %w", err)
		}
	}
	if !manager.Running() || !manager.TunnelReady() {
		startupCtx, finishStartup := d.beginWarpStartup(e, ctx)
		defer finishStartup()
		options := warpOptions(e.cfg.Warp, upstreamURL)
		if options.Way == "" {
			options.PreferredWay = d.rememberedCurrentNetworkWarpWay()
			options.PreferredGateways = d.rememberedCurrentNetworkWarpGateways()
			options.PreferredProfile, options.PreferredCarrier = d.rememberedCurrentNetworkWarpGatewayProfile()
			d.enrichAutomaticWarpOptions(startupCtx, e, &options)

		}
		e.warpSNICandidates = append([]string(nil), options.SNICandidates...)
		options.OnGatewayCheck = func(answered, silent []string) {
			d.recordCurrentNetworkWarpGatewayCheck(answered, silent)
			d.recordOperatorWarpGatewayCheck(options.OperatorKey, answered, silent)
		}
		options.OnReady = func(way string, info warp.Info) {
			d.rememberCurrentNetworkWarpSession(way, info, options.Way == "")
			if options.OperatorKey != "" {
				if options.SNI == "" { d.rememberOperatorSNI(options.OperatorKey, info.SNI) }
				d.rememberOperatorWarpSession(options.OperatorKey, way, info, options.Way == "")
			}
			d.warpReady(e)
		}
		d.stopWarpProvision()
		// WARP Only has no Mozilla session or local Mozilla proxy to carry
		// registration. Ensure Aether's MASQUE identity exists before starting
		// the sidecar; otherwise a fresh install can fail before the tunnel
		// gets a chance to establish itself.
		warpDir := filepath.Join(d.paths.Dir, "warp")
		if !wasRunning && !warp.HasIdentity(warpDir) {
			registerCtx, cancel := context.WithTimeout(startupCtx, warpProvisionTimeout)
			_, registerErr := warp.RegisterWithFallback(registerCtx, d.aetherBinaryPath, warpDir, "")
			cancel()
			if registerErr != nil {
				startErr := fmt.Errorf("registering WARP identity for WARP-only mode: %w", registerErr)
				e.warpMu.Lock()
				e.warpStartErr = startErr
				e.warpMu.Unlock()
				return nil, startErr
			}
			logx.Info("WARP: MASQUE identity registered directly for WARP-only startup")
		}
		if _, err := manager.Start(startupCtx, options); err != nil && !errors.Is(err, warp.ErrAlreadyRunning) {
			e.warpMu.Lock()
			e.warpStartErr = err
			e.warpMu.Unlock()
			return nil, fmt.Errorf("starting WARP-only engine: %w", err)
		}
		if err := waitForWarpManagerReady(startupCtx, manager); err != nil {
			e.warpMu.Lock()
			e.warpStartErr = err
			e.warpMu.Unlock()
			return nil, fmt.Errorf("waiting for WARP-only tunnel readiness: %w", err)
		}
	}
	e.warpMu.Lock()
	e.warpStartErr = nil
	e.warpMu.Unlock()

	target, _ := url.Parse("https://warp.invalid:443")
	server := proxy.Candidate{Addr: "warp", CountryName: "WARP"}
	pass := &guardian.ProxyPassInfo{
		RawToken: "warp-only",
		Claims: guardian.ProxyPassClaims{Exp: time.Now().AddDate(10, 0, 0).Unix()},
		ReceivedAt: time.Now(),
	}
	cfg := e.upstream
	cfg.Guardian = ""
	cfg.ProxyURL, cfg.Server = target, server
	cfg.Pass, cfg.DialUpstream = pass, manager.DialContext
	cfg.UseH3, cfg.UseH1, cfg.WarpOnly = false, false, true
	cfg.Location, cfg.Failover, cfg.Fallback, cfg.Accounts = nil, nil, nil, nil
	cfg.Sessions = 1
	controller, err := proxy.NewController(cfg)
	if err != nil {
		return nil, fmt.Errorf("creating WARP-only controller: %w", err)
	}
	e.upstream, e.connected, e.transport = cfg, true, "warp"
	e.routed.SetWarpOnly(true)
	e.idle.mu.Lock()
	e.selected, e.selectionSource = server, "warp_only"
	e.idle.mu.Unlock()
	// Match Arman v1.0.24: WARP Only relies on Aether's own tunnel
	// supervision and real traffic failures; it does not run an extra
	// ten-second Cloudflare probe loop that can trigger repeated restarts.
	logx.Info("connected through WARP alone; TCP and UDP use Aether, Mozilla is not used")
	return controller, nil
}

// prepareWarp configures the Aether sidecar for WARP Always and scopes
// Mozilla's upstream dials to its loopback SOCKS5 endpoint. Guardian pass
// acquisition is routed through WARP before this function; other control-plane
// requests keep using the existing resolver. Fallback is prewarmed separately
// and is selected only after the direct route fails.
func warpOptions(w config.Warp, upstreamURL string) warp.Options {
	// Arman's v1.0.24 contract defines an unset WARP MTU as 1280.
	// Pass it explicitly so Aether behaves identically instead of relying
	// on a platform/build-specific engine default.
	if w.MTU == 0 {
		w.MTU = 1280
	}
	scan := w.Scan
	if scan == "" {
		// Match Arman's empty warp_scan default: Turbo, the first answering gateway.
		scan = "turbo"
	}
	return warp.Options{
		ScanMode: scan, UpstreamURL: upstreamURL, SNI: w.SNI, IP: w.IP,
		Endpoint: w.Endpoint, MTU: w.MTU, Transport: w.Transport, Noize: w.Noize,
		Fingerprint: w.Fingerprint, Way: w.Way,
	}
}

// warpFailureCanHelp mirrors Arman's v1.0.24 policy: WARP can bypass
// a blocked/unreachable network path, but cannot repair Mozilla account,
// entitlement, quota, server, or location-refusal failures.
func warpFailureCanHelp(code string) bool {
	switch code {
	case proxy.FailureSignIn, proxy.FailureQuota, proxy.FailureNotEntitled,
		proxy.FailureServer, proxy.FailureLocationRefused, proxy.FailureRefused,
		proxy.FailureNoAccount:
		return false
	default:
		return true
	}
}

func warpCanHelp(err error) bool {
	return warpFailureCanHelp(proxy.FailureCode(err))
}

func (d *Daemon) prepareWarp(ctx context.Context, e *proxyEngine, upstream *proxy.ControllerConfig) error {
	switch e.cfg.Warp.Mode {
	case "", config.WarpModeOff:
		return nil
	case config.WarpModeFallback:
		// Direct First starts WARP separately, in parallel with the direct
		// upstream attempt. This function must not route traffic through it.
		return nil
	case config.WarpModeAlways:
	default:
		return fmt.Errorf("unsupported WARP mode %q", e.cfg.Warp.Mode)
	}

	if d.aetherBinaryPath == "" {
		return errors.New("WARP Always requires the packaged Aether engine; this platform has no Aether binary")
	}
	upstreamURL, err := aetherUpstreamURL(e.cfg.Network)
	if err != nil {
		return fmt.Errorf("WARP cannot use the configured upstream proxy: %w", err)
	}
	e.idle.mu.Lock()
	stopped := e.idle.stopped
	e.idle.mu.Unlock()
	if stopped {
		return errors.New("cannot start WARP engine after proxy engine stopped")
	}
	e.warpMu.Lock()
	if e.warpManager == nil {
		e.warpManager = warp.New(d.aetherBinaryPath, filepath.Join(d.paths.Dir, "warp"))
	}
	warpManager := e.warpManager
	e.warpMu.Unlock()
	// Startup can include network probes and Aether readiness waits. Keep
	// warpMu free so Disconnect and status readers remain responsive.
	warpManager.SetNetworkAvailable(netstate.Connected())
	if !warpManager.Running() || !warpManager.TunnelReady() {
		startupCtx, finishStartup := d.beginWarpStartup(e, ctx)
		defer finishStartup()
		options := warpOptions(e.cfg.Warp, upstreamURL)
		if options.Way == "" {
			options.PreferredWay = d.rememberedCurrentNetworkWarpWay()
			options.PreferredGateways = d.rememberedCurrentNetworkWarpGateways()
			options.PreferredProfile, options.PreferredCarrier = d.rememberedCurrentNetworkWarpGatewayProfile()
			d.enrichAutomaticWarpOptions(startupCtx, e, &options)
			d.setEngineWarpOperatorKey(e, options.OperatorKey, e.getWarpOperatorCountry())
		}
		e.warpSNICandidates = append([]string(nil), options.SNICandidates...)
		options.OnGatewayCheck = func(answered, silent []string) {
			d.recordCurrentNetworkWarpGatewayCheck(answered, silent)
			d.recordOperatorWarpGatewayCheck(options.OperatorKey, answered, silent)
		}
		options.OnReady = func(way string, info warp.Info) {
			d.rememberCurrentNetworkWarpSession(way, info, options.Way == "")
			if options.OperatorKey != "" {
				if options.SNI == "" { d.rememberOperatorSNI(options.OperatorKey, info.SNI) }
				d.rememberOperatorWarpSession(options.OperatorKey, way, info, options.Way == "")
			}
			d.warpReady(e)
		}
		d.stopWarpProvision()
		if _, err := warpManager.Start(startupCtx, options); err != nil && !errors.Is(err, warp.ErrAlreadyRunning) {
			e.warpMu.Lock()
			e.warpStartErr = err
			e.warpMu.Unlock()
			return fmt.Errorf("starting WARP engine: %w", err)
		}
		if err := waitForWarpManagerReady(startupCtx, warpManager); err != nil {
			e.warpMu.Lock()
			e.warpStartErr = err
			e.warpMu.Unlock()
			return fmt.Errorf("waiting for WARP engine readiness: %w", err)
		}
	}
	e.warpMu.Lock()
	e.warpStartErr = nil
	e.warpMu.Unlock()
	upstream.DialUpstream = warpManager.DialContext
	// The scoped TCP dialer is TCP-only, so Mozilla's TCP sessions use H2.
	// UDP uses the separate local SOCKS5 UDP ASSOCIATE route below.
	upstream.UseH3 = false
	e.transport = "h2"
	logx.Info("WARP Always is ready; Mozilla upstream uses the loopback Aether route")
	return nil
}


func normalizeWarpPrewarmStartError(err error) error {
	// Manager.Start serializes with the lifetime supervisor. During child
	// teardown Running is cleared before the child pointer is released, so
	// ErrAlreadyRunning can be returned while Running is briefly false.
	// Treat it as an in-flight lifecycle transition and let waitWarpPrewarm
	// require both Running and TunnelReady before routing traffic through it.
	if errors.Is(err, warp.ErrAlreadyRunning) {
		return nil
	}
	return err
}

// prewarmWarp starts Aether without making it the active route. The caller
// can continue its direct connection attempt while Aether discovers a
// gateway and brings up its local SOCKS5 endpoint.
func (d *Daemon) prewarmWarp(e *proxyEngine) <-chan struct{} {
	e.warpMu.Lock()
	if e.warpStartDone != nil {
		select {
		case <-e.warpStartDone:
			// A completed failed start may be retried on the next wake.
			e.warpStartDone = nil
		default:
			done := e.warpStartDone
			e.warpMu.Unlock()
			return done
		}
	}
	if e.warpManager != nil && e.warpManager.Running() {
		done := make(chan struct{})
		close(done)
		e.warpMu.Unlock()
		return done
	}
	if d.aetherBinaryPath == "" {
		e.warpStartErr = errors.New("WARP engine binary is unavailable on this platform")
		done := make(chan struct{})
		close(done)
		e.warpStartDone = done
		e.warpMu.Unlock()
		return done
	}
	if e.warpManager == nil {
		e.warpManager = warp.New(d.aetherBinaryPath, filepath.Join(d.paths.Dir, "warp"))
	}
	manager := e.warpManager
	manager.SetNetworkAvailable(netstate.Connected())
	startCtx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	e.warpStartCancel, e.warpStartDone, e.warpStartErr = cancel, done, nil
	e.warpMu.Unlock()

	go func() {
		upstreamURL, err := aetherUpstreamURL(e.cfg.Network)
		if err == nil {
			options := warpOptions(e.cfg.Warp, upstreamURL)
			if options.Way == "" {
				options.PreferredWay = d.rememberedCurrentNetworkWarpWay()
				options.PreferredGateways = d.rememberedCurrentNetworkWarpGateways()
				options.PreferredProfile, options.PreferredCarrier = d.rememberedCurrentNetworkWarpGatewayProfile()
				d.enrichAutomaticWarpOptions(startCtx, e, &options)
				d.setEngineWarpOperatorKey(e, options.OperatorKey, e.getWarpOperatorCountry())
			}
			e.warpMu.Lock()
			e.warpSNICandidates = append([]string(nil), options.SNICandidates...)
			e.warpMu.Unlock()
			options.OnGatewayCheck = func(answered, silent []string) {
				d.recordCurrentNetworkWarpGatewayCheck(answered, silent)
				d.recordOperatorWarpGatewayCheck(options.OperatorKey, answered, silent)
			}
		options.OnReady = func(way string, info warp.Info) {
				d.rememberCurrentNetworkWarpSession(way, info, options.Way == "")
				if options.OperatorKey != "" {
					if options.SNI == "" { d.rememberOperatorSNI(options.OperatorKey, info.SNI) }
					d.rememberOperatorWarpSession(options.OperatorKey, way, info, options.Way == "")
				}
				d.warpReady(e)
			}
			d.stopWarpProvision()
			_, err = manager.Start(startCtx, options)
			// Aether's lifetime supervisor may win the restart race after a
			// health-triggered child kill. In that case our queued Start sees
			// ErrAlreadyRunning even though the supervisor has restored (or is
			// restoring) the child. Let waitWarpPrewarm verify TunnelReady.
			err = normalizeWarpPrewarmStartError(err)
		}
		e.warpMu.Lock()
		e.warpStartErr = err
		e.warpStartCancel = nil
		e.warpMu.Unlock()
		if err != nil {
			logx.Warn("WARP prewarm failed; direct connection remains available: %s", logx.Err(err))
		} else {
			logx.Info("WARP prewarm ready; direct connection remains the active route")
		}
		close(done)
	}()
	return done
}

// waitWarpPrewarm waits only after the direct route has failed. A failed
// prewarm never affects the direct connection or causes a direct fallback.
const (
	warpTunnelReadyWait = 130 * time.Second
	warpTunnelReadyPoll = 250 * time.Millisecond
)

// waitWarpPrewarm waits only after the direct route has failed. A successful
// process start is not enough: Automatic must not route through an Aether
// child whose MASQUE data tunnel is still down or being rebound to a network.
func waitForWarpManagerReady(ctx context.Context, manager *warp.Manager) error {
	if manager == nil {
		return errors.New("WARP engine is unavailable")
	}
	readyCtx, cancel := context.WithTimeout(ctx, warpTunnelReadyWait)
	defer cancel()
	ticker := time.NewTicker(warpTunnelReadyPoll)
	defer ticker.Stop()
	for {
		if manager.Running() && manager.TunnelReady() {
			return nil
		}
		select {
		case <-readyCtx.Done():
			return fmt.Errorf("waiting for the WARP MASQUE tunnel to become ready: %w", readyCtx.Err())
		case <-ticker.C:
		}
	}
}

func (d *Daemon) waitWarpPrewarm(ctx context.Context, e *proxyEngine, done <-chan struct{}) error {
	if done == nil {
		return errors.New("WARP prewarm was not started")
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-done:
	}

	e.warpMu.Lock()
	startErr, manager := e.warpStartErr, e.warpManager
	e.warpMu.Unlock()
	if startErr != nil {
		return startErr
	}
	return waitForWarpManagerReady(ctx, manager)
}

 
// warpUDPOpener opens one SOCKS5 UDP association through Aether for the
// requested destination. Aether's SOCKS5 listener supports UDP ASSOCIATE
// when its upstream is direct or SOCKS5 (Vista's configured upstream type).
func (d *Daemon) warpUDPOpener(e *proxyEngine) func(context.Context, string) (proxy.UDPTunnel, error) {
	return func(ctx context.Context, authority string) (proxy.UDPTunnel, error) {
		e.warpMu.Lock()
		manager := e.warpManager
		e.warpMu.Unlock()
		if manager == nil || !manager.Running() {
			return nil, errors.New("WARP engine is not running")
		}
		endpoint := manager.Endpoint()
		if endpoint == "" {
			return nil, errors.New("WARP SOCKS5 endpoint is unavailable")
		}
		assoc, err := tun.SOCKS5Associate(ctx, endpoint, "", "")
		if err != nil {
			return nil, fmt.Errorf("opening WARP UDP association: %w", err)
		}
		return &warpUDPTunnel{assoc: assoc, target: authority}, nil
	}
}

// warpUDPTunnel is one destination's UDP flow through Aether's SOCKS5
// UDP ASSOCIATE endpoint.
type warpUDPTunnel struct {
	assoc  *tun.UDPAssociation
	target string
}

func (t *warpUDPTunnel) ReadPacket(p []byte) (int, error) {
	n, _, err := t.assoc.Recv(p)
	return n, err
}

func (t *warpUDPTunnel) WritePacket(p []byte) error {
	return t.assoc.Send(t.target, p)
}

func (t *warpUDPTunnel) Close() error {
	t.assoc.Close()
	return nil
}
