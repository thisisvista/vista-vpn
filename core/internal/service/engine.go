package service

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/thisisvista/vista-vpn/core/internal/config"
	"github.com/thisisvista/vista-vpn/core/internal/controlplane"
	"github.com/thisisvista/vista-vpn/core/internal/logx"
	"github.com/thisisvista/vista-vpn/core/internal/netstate"
	"github.com/thisisvista/vista-vpn/core/internal/proxy"
	"github.com/thisisvista/vista-vpn/core/internal/serverlist"
	"github.com/thisisvista/vista-vpn/core/internal/warp"
)

// errNoAccounts reports that the service has no enabled account to use.
var errNoAccounts = errors.New("no enabled accounts")

// proxyEngine is one running instance of the proxy: the SOCKS5/HTTP
// listener, the upstream controller, and the location it was started for.
// Settings changes stop it and start a new one.
//
// An engine starts asleep (sleep.go): the listener opens at once, but
// nothing is sent to Mozilla until something needs the upstream (a client
// connection, a connection test, or a real-delay test). The first wake
// selects the server and connects (connectEngine); later wakes after
// proxy.idle_sleep reuse that server (reconnectEngine).
type proxyEngine struct {
	// controller is the upstream: nil while the proxy sleeps.
	// Use currentController or reserve, not the field.
	controller *proxy.Controller
	// warpManager owns the optional Aether process for this engine lifetime.
	warpMu         sync.Mutex
	warpManager    *warp.Manager
	warpStartCancel context.CancelFunc
	warpStartDone   chan struct{}
	warpStartErr    error
	warpSNICandidates []string
	warpOperatorKey string // opaque ASN digest; guarded by warpMu
	warpOperatorCountry string // transient country code used for startup timing; guarded by warpMu
	warpOperatorNetwork string // network fingerprint associated with the operator key
	// cfg is the configuration the engine was started with.
	cfg config.Config
	// upstream is what a controller is built from when the proxy wakes.
	// Until the first wake (connected false) it has no server; the first
	// wake selects one. Both are guarded by idle.wakeMu.
	upstream  proxy.ControllerConfig
	connected bool
	// warpOnly includes the persistent setting and the temporary Servers-page choice.
	warpOnly bool
	// statusFile is the status.json path (fixed for the engine's life).
	statusFile string
	idle       idleState
	// routed is what clients connect through: the controller, or directly
	// for destinations the routing rules send there.
	routed   *proxy.RoutedOpener
	listener net.Listener
	// tunSOCKS serves the TUN listener's connections (tun.go).
	tunSOCKS  *proxy.SOCKSServer
	transport string
	// lastController retains the adaptive transport choice while the engine sleeps.
	lastController atomic.Pointer[proxy.Controller]
	warpWatchStarted atomic.Bool
	warpAttempted atomic.Bool // whether this wake actually used a WARP path
	startedAt    time.Time
	// selected and selectionSource are guarded by idle.mu: before the
	// first wake they show the expected choice (expectedSelection), which
	// the first wake replaces with the real one.
	selected        proxy.Candidate
	selectionSource string
}

// selection returns the engine's location and how it was chosen.
func (e *proxyEngine) selection() (proxy.Candidate, string) {
	e.idle.mu.Lock()
	defer e.idle.mu.Unlock()
	return e.selected, e.selectionSource
}

func (d *Daemon) setEngineWarpOperatorKey(e *proxyEngine, key, country string) {
	if e == nil { return }
	identity := d.currentNetworkIdentity()
	if validNetworkIdentity(identity) && validNetworkIdentity(key) {
		netstate.SetLabel(key)
	} else {
		netstate.SetLabel("")
	}
	e.warpMu.Lock()
	e.warpOperatorKey = key
	e.warpOperatorCountry = country
	e.warpOperatorNetwork = identity
	e.warpMu.Unlock()
}

// engineWarpOperatorKey reuses the ASN lookup for the same physical network,
// and refreshes it after Android reports a different network fingerprint.
func (d *Daemon) engineWarpOperatorKey(ctx context.Context, e *proxyEngine) string {
	if e == nil { return "" }
	identity := d.currentNetworkIdentity()
	e.warpMu.Lock()
	if validNetworkIdentity(identity) && e.warpOperatorNetwork == identity && validNetworkIdentity(e.warpOperatorKey) {
		key := e.warpOperatorKey
		e.warpMu.Unlock()
		netstate.SetLabel(key)
		return key
	}
	e.warpOperatorKey = ""
	e.warpOperatorCountry = ""
	e.warpOperatorNetwork = identity
	e.warpMu.Unlock()
	key, country, err := d.cachedNetworkOperator(ctx)
	if err != nil { return "" }
	// The ASN lookup may finish after Android has switched physical networks.
	// Never bind the previous network's operator to the new route identity.
	if validNetworkIdentity(identity) && d.currentNetworkIdentity() != identity {
		return ""
	}
	d.setEngineWarpOperatorKey(e, key, country)
	return key
}

func (e *proxyEngine) getWarpOperatorKey() string {
	e.warpMu.Lock()
	defer e.warpMu.Unlock()
	return e.warpOperatorKey
}

func (e *proxyEngine) getWarpOperatorCountry() string {
	e.warpMu.Lock()
	defer e.warpMu.Unlock()
	return e.warpOperatorCountry
}

func (d *Daemon) rememberEngineNeedsWarp(e *proxyEngine) {
	operatorKey := ""
	if e != nil { operatorKey = e.getWarpOperatorKey() }
	d.forgetDirectRoute(operatorKey)
	d.rememberCurrentNetworkNeedsWarp()
	if e != nil { d.rememberOperatorNeedsWarp(operatorKey) }
}

func (d *Daemon) forgetEngineNeedsWarp(e *proxyEngine) {
	operatorKey := ""
	if e != nil { operatorKey = e.getWarpOperatorKey() }
	d.forgetCurrentNetworkNeedsWarp()
	if e != nil { d.forgetOperatorNeedsWarp(operatorKey) }
	d.rememberDirectRoute(operatorKey)
}

// warpAllowed mirrors Arman's warpWanted: WARP cannot be used when the
// build has no Aether engine or the user's own upstream proxy is active.
func (d *Daemon) warpAvailable() bool {
	return d.aetherBinaryPath != ""
}

// warpAllowed mirrors Arman's warpWanted: WARP fallback/Always is unavailable
// while the user's own upstream proxy is active. WARP Only and the temporary
// Servers-page choice are separate policies and may still select WARP.
func (d *Daemon) warpAllowed(cfg config.Config) bool {
	return d.warpAvailable() && cfg.Network.UpstreamProxyInUse() == ""
}

// warpOnlyAvailable mirrors Arman's warpOnly, which is independent of the
// upstream-proxy setting.
func (d *Daemon) warpOnlyAvailable(cfg config.Config) bool {
	return d.warpAvailable() && (cfg.Warp.Mode == config.WarpModeOnly || d.warpChosen.Load())
}

// startEngine opens the SOCKS5/HTTP listener and returns an engine that
// sleeps until first used; it sends nothing to Mozilla. It fails for a
// taken listen address, with no account, or when every account waits for
// a quota reset or a new sign-in (read from the local account state).
func (d *Daemon) startEngine(reuseWarp *warp.Manager) (*proxyEngine, error) {
	cfg := d.config()
	if !d.warpAvailable() || (cfg.Network.UpstreamProxyInUse() != "" && cfg.Warp.Mode != config.WarpModeOnly) {
		// Match Arman's warpWanted: an active upstream proxy disables
		// fallback/Always, but warpOnly is an independent explicit route.
		cfg.Warp.Mode = config.WarpModeOff
	}
	// A taken listen address is reported first, whatever the accounts.
	ln, err := listenTCP(ListenerProxy, cfg.Proxy.Listen)
	if err != nil {
		return nil, err
	}
	if d.mgr.Len() == 0 {
		_ = ln.Close()
		return nil, errNoAccounts
	}
	if _, err := d.mgr.Candidate(nil); err != nil {
		_ = ln.Close()
		return nil, err
	}

	engine := &proxyEngine{
		cfg: cfg,
		warpOnly: d.warpOnlyAvailable(cfg),
		upstream: proxy.ControllerConfig{
			Guardian:   cfg.Network.GuardianEndpoint,
			Timeout:    connectTimeout,
			Transports: proxy.TransportOrder(engineTransport(cfg)),
			UseH3:      engineTransport(cfg) == "h3",
			UseH1:      engineTransport(cfg) == "h1",
			Sessions:   cfg.Proxy.UpstreamConnections,
			StatusFile: d.paths.Status,
			Accounts:   d.pool,
		},
		statusFile: d.paths.Status,
		listener:   ln,
		transport:  engineTransport(cfg),
		startedAt:  time.Now(),
	}
	if reuseWarp != nil && reuseWarp.Running() {
		engine.warpManager = reuseWarp
		ready := make(chan struct{})
		close(ready)
		engine.warpStartDone = ready
	}
	engine.selected, engine.selectionSource = d.expectedSelection(cfg)
	engine.idle.lastUsed, engine.idle.sleeping = engine.startedAt, engine.startedAt
	routed := proxy.NewRoutedOpener(&engineUpstream{d: d, engine: engine})
	routed.SetRouter(d.currentRouter())
	routed.SetWarpOtherPorts(cfg.Routing.WarpOtherPorts)
	engine.routed = routed
	socks := proxy.NewSOCKSServer(routed, config.HandshakeTimeout, config.IdleTimeout, cfg.Proxy.MaxConnections)
	socks.Auth = proxy.SOCKSCredentials(cfg.Proxy.Username, cfg.Proxy.Password)
	socks.Notices = d.notices
	socks.Conns, socks.Transport = d.conns, engine.currentTransport
	if socks.Auth == nil && !hostIsLoopbackListen(cfg.Proxy.Listen) {
		logx.Warn("the SOCKS5 proxy is reachable from other devices without a password; set proxy.username and proxy.password listen=%s", cfg.Proxy.Listen)
	}
	go proxy.ServeSOCKS(ln, socks)
	tunUser, tunPassword := d.tunCredentials()
	tunSOCKS := proxy.NewSOCKSServer(routed, config.HandshakeTimeout, config.IdleTimeout, tunMaxConnections)
	tunSOCKS.Auth = proxy.SOCKSCredentials(tunUser, tunPassword)
	tunSOCKS.Notices = d.notices
	tunSOCKS.Conns, tunSOCKS.Inbound, tunSOCKS.Transport = d.conns, "tun", engine.currentTransport
	tunSOCKS.Allow, tunSOCKS.AllowUDP = d.TunnelAllows, d.TunnelAllowsUDP
	engine.tunSOCKS = tunSOCKS
	if err := proxy.WriteIdleStatus(engine.statusFile, proxy.StatusSleeping); err != nil {
		logx.Warn("writing status file failed path=%s err=%s", engine.statusFile, logx.Err(err))
	}
	logx.Info("SOCKS5 proxy started listen=%s transport=%s; it connects to Mozilla when a connection needs it", ln.Addr().String(), engine.transport)
	return engine, nil
}

// chosenCountry reports whether the user chose a country: not the
// recommended location (an empty country), not the fastest one, and no
// server set by hand.
func chosenCountry(p config.Proxy) bool {
	country := strings.TrimSpace(p.Country)
	return strings.TrimSpace(p.Server) == "" && country != "" && !strings.EqualFold(country, proxy.FastestCountry)
}

// expectedSelection is the location the status shows before the first
// wake: the configured server, or the persisted choice when it suits the
// configured country. It reads only local files.
func (d *Daemon) expectedSelection(cfg config.Config) (proxy.Candidate, string) {
	if server := strings.TrimSpace(cfg.Proxy.Server); server != "" {
		return proxy.Candidate{Addr: server}, "configured_proxy"
	}
	country := strings.TrimSpace(cfg.Proxy.Country)
	if strings.EqualFold(country, proxy.FastestCountry) {
		return proxy.Candidate{}, ""
	}
	if persisted, ok := proxy.PersistedSelection(d.paths.Selection, country); ok {
		return persisted, "persisted"
	}
	return proxy.Candidate{}, ""
}

// configureWarpFallback lets a live controller switch from Direct to the
// already-started Aether route if a later session rebuild fails. WARP remains
// opt-in and is not selected until the direct session has failed.
func (d *Daemon) configureWarpFallback(e *proxyEngine, cfg *proxy.ControllerConfig) {
	if e.cfg.Warp.Mode != config.WarpModeFallback {
		return
	}
	cfg.OnUpstreamFailure = func(directErr error) (proxy.UpstreamDialer, error) {
		if !warpCanHelp(directErr) {
			return nil, fmt.Errorf("WARP cannot help with this upstream failure (reason=%s): %w", proxy.FailureCode(directErr), directErr)
		}
		// From this point the wake has selected the WARP fallback route.
		// If prewarm or the first scoped dial fails, do not charge it as a
		// second Direct/Guardian failure in the explicit-connect retry budget.
		e.warpAttempted.Store(true)
		ready := d.prewarmWarp(e)
		waitCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if err := d.waitWarpPrewarm(waitCtx, e, ready); err != nil {
			return nil, fmt.Errorf("waiting for WARP fallback: %w", err)
		}
		e.warpMu.Lock()
		manager := e.warpManager
		e.warpMu.Unlock()
		if manager == nil {
			return nil, errors.New("WARP engine is unavailable")
		}
		logx.Warn("direct upstream session failed; preparing TCP and UDP sessions to use WARP fallback err=%s", logx.Err(directErr))
		// Do not persist a WARP requirement at TCP-dial time: the TLS
		// handshake and Mozilla upstream session may still fail. The
		// successful session-rebuild callback records it after dialSession
		// has established a complete upstream session.
		return manager.DialContext, nil
	}
}


// warpFallbackHeadStart gives Iranian networks Arman's shorter Direct-first
// window before Aether starts in parallel. Other networks retain five seconds.
// WARP is still only selected after the direct upstream fails.
func warpFallbackHeadStart(country string) time.Duration {
	// Arman gives Iranian networks a shorter Direct-first window; all other
	// networks retain the five-second head start, independent of platform.
	if strings.EqualFold(strings.TrimSpace(country), "IR") {
		return 2 * time.Second
	}
	return 5 * time.Second
}

// warpRecoveryKey identifies the physical network/operator for a one-shot
// Direct-recovery hint. Prefer the opaque ASN key; fall back to Android's
// one-way network fingerprint when operator metadata is unavailable.
func (d *Daemon) warpRecoveryKey(e *proxyEngine) string {
	if e != nil {
		if key := e.getWarpOperatorKey(); key != "" {
			return key
		}
	}
	return d.currentNetworkIdentity()
}

// noteDirectWarpRecovery records Arman's "directAgain" behavior without
// changing the currently active WARP route.
func (d *Daemon) noteDirectWarpRecovery(e *proxyEngine) {
	key := d.warpRecoveryKey(e)
	if key == "" {
		return
	}
	d.warpDirectRecovered.Store(&key)
}

// warpFallbackHeadStartFor consumes the recovery hint once. The next
// Direct-first attempt starts WARP immediately so it is ready if Direct fails.
func (d *Daemon) warpFallbackHeadStartFor(e *proxyEngine) time.Duration {
	key := d.warpRecoveryKey(e)
	if recovered := d.warpDirectRecovered.Swap(nil); recovered != nil && key != "" && *recovered == key {
		logx.Info("Direct recovered on this network previously; prewarming WARP immediately for the next Direct-first attempt")
		return 0
	}
	return warpFallbackHeadStart(e.getWarpOperatorCountry())
}

// rememberedWarpPreferred applies the route precedence shared by first
// connect and reconnect: this network's confirmed WARP need wins; otherwise
// a recent Direct success on this network or operator cancels older operator
// WARP history.
func rememberedWarpPreferred(networkNeedsWarp, networkPrefersDirect, operatorNeedsWarp, operatorPrefersDirect bool) bool {
	return networkNeedsWarp || (!networkPrefersDirect && !operatorPrefersDirect && operatorNeedsWarp)
}

// stopUnusedWarpPrewarm stops an Aether process that was started during the
// Direct head-start but was not needed because the Mozilla route succeeded.
func (d *Daemon) stopUnusedWarpPrewarm(e *proxyEngine) {
	if e == nil {
		return
	}
	e.warpMu.Lock()
	if e.warpStartCancel != nil {
		e.warpStartCancel()
	}
	manager := e.warpManager
	e.warpMu.Unlock()
	if manager != nil && manager.Running() {
		if err := manager.Stop(); err != nil && !errors.Is(err, warp.ErrNotRunning) {
			logx.Debug("stopping unused WARP prewarm: %s", logx.Err(err))
		}
	}
}

// connectEngine is the first wake: it fetches the server list and a pass
// (together), resolves "fastest" with that pass, selects the upstream, and
// builds the controller with its first H2/H3 session. idle.wakeMu is held.
func (d *Daemon) connectEngine(ctx context.Context, e *proxyEngine) (*proxy.Controller, error) {
	cfg := e.cfg
	e.warpAttempted.Store(false)
	if e.warpOnly {
		return d.connectWarpOnly(ctx, e)
	}
	if cfg.Warp.Mode == config.WarpModeFallback {
		d.engineWarpOperatorKey(ctx, e)
	}
	networkNeedsWarp := d.networkNeedsWarp()
	networkPrefersDirect := d.networkPrefersDirect()
	operatorNeedsWarp := d.operatorNeedsWarp(e.getWarpOperatorKey())
	operatorPrefersDirect := d.operatorPrefersDirect(e.getWarpOperatorKey())
	// A proven route on this exact network outranks operator-wide history.
	// A recent Direct success for this operator also clears an older WARP
	// requirement for another network, matching Arman's operator memory.
	knownWarp := cfg.Warp.Mode == config.WarpModeFallback &&
		rememberedWarpPreferred(networkNeedsWarp, networkPrefersDirect, operatorNeedsWarp, operatorPrefersDirect)
	var prewarmStarted atomic.Bool
	var headStartTimer *time.Timer
	// Match Arman's connectWithWarp timing: the Direct head start begins
	// before Guardian acquisition and server selection, not just before the
	// first Mozilla TCP session. If a remembered WARP route is unavailable,
	// fall back to Direct-first and start the ordinary parallel prewarm.
	startDirectHeadStart := func() {
		if headStartTimer != nil || cfg.Warp.Mode != config.WarpModeFallback {
			return
		}
		headStartTimer = time.AfterFunc(d.warpFallbackHeadStartFor(e), func() {
			prewarmStarted.Store(true)
			d.prewarmWarp(e)
		})
	}
	if !knownWarp {
		startDirectHeadStart()
	}
	defer func() {
		if headStartTimer != nil {
			headStartTimer.Stop()
		}
	}()
	var warpReady <-chan struct{}
	if knownWarp {
		// Networks or operators previously recorded as requiring WARP get it ready early.
		warpReady = d.prewarmWarp(e)
	}
	if cfg.Warp.Mode == config.WarpModeAlways {
		e.warpAttempted.Store(true)
		// Always must bring Aether up alongside Guardian acquisition. Otherwise a
		// blocked/slow direct pass can prevent prepareWarp from ever being reached.
		logx.Info("WARP Always: preparing Aether before Guardian pass acquisition")
		warpReady = d.prewarmWarp(e)
	}
	server := strings.TrimSpace(cfg.Proxy.Server)
	country := strings.TrimSpace(cfg.Proxy.Country)

	listed := make(chan []serverlist.Country, 1)
	go func() { listed <- d.refreshLocations(cfg) }()
	var preferredTransport http.RoundTripper
	warpPassAttempted := false
	if cfg.Warp.Mode == config.WarpModeAlways {
		if warpErr := d.waitWarpPrewarm(ctx, e, warpReady); warpErr != nil {
			return nil, fmt.Errorf("WARP Always did not become ready before Guardian pass acquisition: %w", warpErr)
		}
		e.warpMu.Lock()
		manager := e.warpManager
		e.warpMu.Unlock()
		if manager == nil {
			return nil, errors.New("WARP Always has no ready Aether manager for Guardian pass acquisition")
		}
		preferredTransport = controlplane.NewTransport(manager.DialContext)
		warpPassAttempted = true
	}
	if knownWarp {
		if warpErr := d.waitWarpPrewarm(ctx, e, warpReady); warpErr == nil {
			e.warpMu.Lock()
			manager := e.warpManager
			e.warpMu.Unlock()
			if manager != nil {
				preferredTransport = controlplane.NewTransport(manager.DialContext)
				warpPassAttempted = true
				e.warpAttempted.Store(true)
				logx.Info("this network previously needed WARP; requesting the Guardian pass through WARP first")
			}
		} else {
			// Arman's saved-WARP path is a preference, not a lock. If its
			// tunnel cannot be restored, try Direct and prewarm WARP beside
			// that attempt rather than delaying recovery until Mozilla fails.
			logx.Warn("remembered WARP route is not ready; falling back to Direct-first with parallel WARP prewarm: %s", logx.Err(warpErr))
			knownWarp = false
			warpReady = nil
			startDirectHeadStart()
		}
	}
	passCtx, cancel := context.WithTimeout(ctx, proxy.PassRenewTimeout)
	auth, pass, _, err := d.pool.AcquirePassForMode(
		passCtx, e.upstream.Guardian, preferredTransport,
		knownWarp || cfg.Warp.Mode == config.WarpModeAlways,
		cfg.Warp.Mode == config.WarpModeAlways,
	)
	cancel()
	if err != nil && !errors.Is(err, errNoAccounts) && warpCanHelp(err) &&
		(cfg.Warp.Mode == config.WarpModeFallback || cfg.Warp.Mode == config.WarpModeAlways) && !warpPassAttempted {
		if warpReady == nil {
			warpReady = d.prewarmWarp(e)
		}
		logx.Warn("Guardian pass request failed; waiting for automatic WARP startup before retrying direct Guardian access err=%s", logx.Err(err))
		if warpErr := d.waitWarpPrewarm(ctx, e, warpReady); warpErr == nil {
			e.warpMu.Lock()
			manager := e.warpManager
			e.warpMu.Unlock()
			if manager == nil {
				err = errors.New("WARP engine is unavailable for Guardian fallback")
			} else {
				logx.Info("WARP is ready; retrying the Guardian pass request through WARP")
				retryCtx, retryCancel := context.WithTimeout(ctx, proxy.PassRenewTimeout)
				transport := controlplane.NewTransport(manager.DialContext)
				auth, pass, err = d.pool.AcquirePassWithTransport(retryCtx, e.upstream.Guardian, transport)
				retryCancel()
				if err == nil {
					// Guardian was reachable only through the ready WARP tunnel.
					// Arman's active-WARP location rule also applies to this first
					// connection, even though the route-memory snapshot was Direct-first.
					// Persist the WARP requirement only after the Mozilla controller
					// itself has connected successfully through this route.
					warpPassAttempted = true
				e.warpAttempted.Store(true)
				}
			}
			if err != nil {
				logx.Warn("Guardian pass retry after WARP startup failed err=%s", logx.Err(err))
			} else {
				logx.Info("Guardian pass request succeeded after WARP startup; Mozilla connection will continue")
			}
		} else {
			logx.Warn("Guardian pass retry skipped because WARP did not become ready: %s", logx.Err(warpErr))
		}
	}
	if err != nil {
		return nil, err
	}
	// The pass is here: with a list from before (saved or fetched earlier)
	// the connection need not wait for the new one, which still replaces
	// it for the location choices when it arrives.
	var countries []serverlist.Country
	select {
	case countries = <-listed:
	default:
		d.mu.Lock()
		known := d.countries
		d.mu.Unlock()
		if len(known) == 0 || server != "" {
			select {
			case countries = <-listed:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		} else {
			logx.Debug("server list still loading; connecting with the one from before")
			countries = known
		}
	}
	proxy.LogPassTimeCorrection(pass)

	fastest := server == "" && strings.EqualFold(country, proxy.FastestCountry)
	if fastest {
		country = d.resolveFastestCountry(ctx, pass.RawToken)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	selected, fromState, err := proxy.ResolveWithStateAndCountry(server, country, countries, d.paths.Selection, d.failover.Avoided)
	if err != nil {
		return nil, fmt.Errorf("selecting proxy: %w", err)
	}
	// The recommended location has a single server; while that is
	// avoided, another location's stands in.
	var fallback func() []proxy.Candidate
	standIn := false
	if server == "" && country == "" {
		fallback = d.recommendedFallback
		if next, ok := d.failover.Instead(proxy.LocationCandidates(countries, country), fallback(), selected); ok {
			logx.Info("the recommended location's server failed recently; connecting to another location's for now from=%s to=%s country=%s",
				selected.Addr, next.Addr, next.CountryCodeOrUnknown())
			selected, fromState, standIn = next, false, true
		}
	}
	// Keep the failover pool aligned with the actual selected location.
	// It starts as the configured/recommended location and changes together
	// with the candidate when WARP selects a fixed nearby country.
	selectedLocation := proxy.LocationCandidates(countries, country)
	// When Automatic has already brought WARP up, do not use Mozilla's
	// recommended anycast endpoint: it can land far from the WARP egress.
	// Prefer a fixed Mozilla location in the Cloudflare colo country, then
	// the established European fallback order. Explicit user selections and
	// an already-required stand-in are never overridden.
	if server == "" && country == "" && !standIn && cfg.Warp.Mode == config.WarpModeFallback {
		e.warpMu.Lock()
		manager := e.warpManager
		e.warpMu.Unlock()
		if shouldUseWarpNearbyLocation(cfg.Warp.Mode, knownWarp || warpPassAttempted, manager != nil && manager.TunnelReady()) {
			if candidate, location, code, ok := warpNearbyLocation(countries, manager.Info().Colo); ok {
				logx.Info("WARP: replacing recommended anycast location with a fixed nearby location colo=%s country=%s", manager.Info().Colo, code)
				selected, selectedLocation, fromState, standIn = candidate, location, false, true
			}
		}
	}
	selectionSource := "single_available_location"
	switch {
	case standIn:
		selectionSource = "server_failover"
	case server != "":
		selectionSource = "configured_proxy"
	case fromState:
		selectionSource = "persisted"
	case fastest && country != "":
		selectionSource = "fastest_location"
	case fastest:
		selectionSource = "fastest_fallback"
	case country != "":
		selectionSource = "configured_country"
	case selected.IsRecommended():
		selectionSource = "recommended_location"
	}
	proxyURL, err := proxy.NormalizeURL(selected.Addr)
	if err != nil {
		return nil, fmt.Errorf("invalid proxy %q: %w", selected.Addr, err)
	}

	sessionStart := time.Now()
	upstream := e.upstream
	upstream.ProxyURL = proxyURL
	upstream.ChosenLocation = chosenCountry(cfg.Proxy)
	upstream.Server = selected
	if server == "" {
		// A server set by hand stays; a selected one may move within its
		// location when it keeps failing.
		upstream.Location = selectedLocation
		upstream.Failover = d.failover
		upstream.Fallback = fallback
	}
	if e.cfg.Warp.Mode == config.WarpModeAlways && warpReady != nil {
		if err := d.waitWarpPrewarm(ctx, e, warpReady); err != nil {
			return nil, fmt.Errorf("WARP Always did not become ready before Mozilla startup: %w", err)
		}
	}
	if err := d.prepareWarp(ctx, e, &upstream); err != nil {
		return nil, err
	}
	d.configureWarpFallback(e, &upstream)
	withPass := upstream
	if knownWarp || warpPassAttempted {
		if warpErr := d.waitWarpPrewarm(ctx, e, warpReady); warpErr == nil {
			e.warpMu.Lock()
			manager := e.warpManager
			e.warpMu.Unlock()
			if manager != nil {
				withPass.DialUpstream = manager.DialContext
				e.warpAttempted.Store(true)
				if knownWarp {
					logx.Info("reusing the saved network/operator WARP preference for the Mozilla upstream")
				} else {
					logx.Info("Guardian required WARP; routing the Mozilla connection through the same ready WARP tunnel")
				}
			}
		}
	}
	withPass.Auth, withPass.Pass = auth, pass
	controller, err := proxy.NewController(withPass)
	if err == nil && controller != nil && !controller.UsesScopedUpstream() && prewarmStarted.Load() {
		d.stopUnusedWarpPrewarm(e)
	}
	if err == nil && controller != nil && controller.UsesScopedUpstream() && warpPassAttempted && !knownWarp && cfg.Warp.Mode == config.WarpModeFallback {
		d.rememberEngineNeedsWarp(e)
	}
	if err != nil && knownWarp && ctx.Err() == nil {
		// A saved preference is not a permanent lock: if WARP is unavailable
		// today, give the ordinary Direct route a chance before failing.
		directConfig := upstream
		directConfig.Auth, directConfig.Pass = auth, pass
		if directController, directErr := proxy.NewController(directConfig); directErr == nil {
			controller, err, withPass = directController, nil, directConfig
			logx.Warn("saved WARP route failed on this attempt; Direct recovered the connection")
		} else {
			err = directErr
		}
	}
	if err != nil && ctx.Err() == nil && fallback != nil && !standIn && selected.IsRecommended() {
		if next, ok := upstream.Failover.StandInAfterTimeout(fallback(), selected, err); ok {
			if nextURL, urlErr := proxy.NormalizeURL(next.Addr); urlErr == nil {
				logx.Info("recommended server timed out on first connect; trying a stand-in from=%s to=%s", selected.Addr, next.Addr)
				withPass.Server, withPass.ProxyURL = next, nextURL
				if alternate, alternateErr := proxy.NewController(withPass); alternateErr == nil {
					upstream.Failover.StandInConnected(selected)
					controller, err = alternate, nil
					upstream.Server, upstream.ProxyURL = next, nextURL
					selected, standIn, selectionSource = next, true, "server_failover"
				} else {
					logx.Warn("recommended server's stand-in did not connect proxy=%s err=%s", next.Addr, logx.Err(alternateErr))
				}
			}
		}
	}
	if err != nil && ctx.Err() == nil && cfg.Warp.Mode == config.WarpModeFallback && warpCanHelp(err) {
		if warpReady == nil {
			warpReady = d.prewarmWarp(e)
		}
		if warpErr := d.waitWarpPrewarm(ctx, e, warpReady); warpErr == nil {
			e.warpMu.Lock()
			manager := e.warpManager
			e.warpMu.Unlock()
			warpConfig := withPass
			warpConfig.DialUpstream = manager.DialContext
			e.warpAttempted.Store(true)
			// Arman's connectWithWarp runs the connection path again after WARP
			// becomes ready. Reproduce its location decision here: the original
			// Direct attempt may have selected Mozilla's anycast endpoint before
			// Aether had a colo, which can resolve to a distant Fastly site.
			if server == "" && country == "" && !standIn {
				if candidate, location, code, ok := warpNearbyLocation(countries, manager.Info().Colo); ok {
					if proxyURL, urlErr := proxy.NormalizeURL(candidate.Addr); urlErr == nil {
						warpConfig.Server, warpConfig.ProxyURL = candidate, proxyURL
						warpConfig.Location, warpConfig.Failover, warpConfig.Fallback = location, d.failover, fallback
						upstream.Server, upstream.ProxyURL = candidate, proxyURL
						upstream.Location, upstream.Failover, upstream.Fallback = location, d.failover, fallback
						selected, fromState, standIn = candidate, false, true
						selectionSource = "server_failover"
						logx.Info("WARP: retrying Mozilla through a fixed nearby location after Direct failed colo=%s country=%s proxy=%s", manager.Info().Colo, code, candidate.Addr)
					}
				}
			}
			// The controller skips QUIC on this TCP-only scoped route and
			// continues through the configured TCP transport fallbacks.
			if alternate, warpConnectErr := proxy.NewController(warpConfig); warpConnectErr == nil {
				controller, err = alternate, nil
				d.rememberEngineNeedsWarp(e)
				logx.Info("direct upstream failed; connected through the prewarmed WARP route")
			} else {
				logx.Warn("direct and WARP fallback connections failed direct_err=%s warp_err=%s", logx.Err(err), logx.Err(warpConnectErr))
			}
		} else {
			logx.Warn("direct upstream failed and WARP was not ready: %s", logx.Err(warpErr))
		}
	}
	// The controller's built-in Direct-to-WARP fallback can succeed inside
	// NewController, so err is nil even though the recommended anycast server
	// was selected before Aether exposed its colo. Re-run the location choice
	// now that WARP is the actual upstream; otherwise Automatic can remain on
	// a distant anycast edge (the Ghana symptom reported on IranCell).
	if err == nil && controller != nil && controller.UsesScopedUpstream() &&
		cfg.Warp.Mode == config.WarpModeFallback && server == "" && country == "" && !standIn {
		e.warpMu.Lock()
		manager := e.warpManager
		e.warpMu.Unlock()
		if manager != nil && manager.TunnelReady() {
			if candidate, location, code, ok := warpNearbyLocation(countries, manager.Info().Colo); ok && candidate.Addr != selected.Addr {
				if proxyURL, urlErr := proxy.NormalizeURL(candidate.Addr); urlErr == nil {
					warpConfig := withPass
					warpConfig.Server, warpConfig.ProxyURL = candidate, proxyURL
					warpConfig.Location, warpConfig.Failover, warpConfig.Fallback = location, d.failover, fallback
					warpConfig.DialUpstream = manager.DialContext
					if alternate, alternateErr := proxy.NewController(warpConfig); alternateErr == nil {
						if closeErr := controller.Close(); closeErr != nil {
							logx.Warn("closing the initial WARP-backed anycast controller failed: %s", logx.Err(closeErr))
						}
						controller, withPass = alternate, warpConfig
						upstream.Server, upstream.ProxyURL = candidate, proxyURL
						upstream.Location, upstream.Failover, upstream.Fallback = location, d.failover, fallback
						selected, fromState, standIn = candidate, false, true
						selectionSource = "server_failover"
						logx.Info("WARP: replaced the successful recommended anycast route with a fixed nearby location colo=%s country=%s proxy=%s", manager.Info().Colo, code, candidate.Addr)
					} else {
						logx.Warn("WARP nearby-location retry failed; keeping the working anycast route colo=%s country=%s err=%s", manager.Info().Colo, code, logx.Err(alternateErr))
					}
				}
			}
		}
	}
	if err == nil && controller != nil && !controller.UsesScopedUpstream() {
		// A successful Direct session proves this network no longer needs
		// the remembered WARP-first preference.
		d.forgetEngineNeedsWarp(e)
	}
	if err != nil {
		// A server that keeps failing to connect gives way to another of
		// the location, saved as the persisted choice that the next wake
		// selects.
		if next, ok := upstream.Failover.Failed(upstream.Location, fallbackList(upstream.Fallback), selected, err); ok {
			e.serverSwitched(next)
		}
		return nil, fmt.Errorf("establishing upstream proxy session: %w", err)
	}
	// A stand-in is not saved: the recommended location accepts any
	// persisted server, and would keep it.
	if server == "" && !standIn {
		if err := proxy.SaveSelection(d.paths.Selection, selected); err != nil {
			logx.Warn("saving proxy selection failed path=%s err=%s", d.paths.Selection, logx.Err(err))
		}
	}
	e.upstream, e.connected = upstream, true
	e.idle.mu.Lock()
	e.selected, e.selectionSource = selected, selectionSource
	e.idle.mu.Unlock()

	logx.Info("connected to Mozilla upstream=%s account=%s proxy_pass_exp=%s transport=%s upstream_conns=%d",
		selected.Addr, logx.Email(d.pool.ActiveName()), pass.ExpiresAt().Format(time.RFC3339), engineTransport(cfg), cfg.Proxy.UpstreamConnections)
	logx.Info("upstream selected configured_country=%q configured_country_code=%s proxy=%s selection_source=%s upstream_session_establish_latency=%s",
		selected.CountryNameOrUnknown(), selected.CountryCodeOrUnknown(), selected.Addr, selectionSource, time.Since(sessionStart).Round(time.Millisecond))
	if e.cfg.Warp.Mode != "" && e.cfg.Warp.Mode != config.WarpModeOff {
		go d.provisionWarp()
	}
	return controller, nil
}

// reconnectEngine wakes an engine that was connected before: a new pass
// and session for the same server (or the one the failover moved to),
// without selecting or measuring again. idle.wakeMu is held.
func (d *Daemon) reconnectEngine(ctx context.Context, e *proxyEngine) (*proxy.Controller, error) {
	e.warpAttempted.Store(false)
	if e.warpOnly {
		return d.connectWarpOnly(ctx, e)
	}
	var warpReady <-chan struct{}
	if e.cfg.Warp.Mode == config.WarpModeFallback {
		d.engineWarpOperatorKey(ctx, e)
	}
	networkNeedsWarp := d.networkNeedsWarp()
	networkPrefersDirect := d.networkPrefersDirect()
	operatorNeedsWarp := d.operatorNeedsWarp(e.getWarpOperatorKey())
	operatorPrefersDirect := d.operatorPrefersDirect(e.getWarpOperatorKey())
	knownWarp := e.cfg.Warp.Mode == config.WarpModeFallback &&
		rememberedWarpPreferred(networkNeedsWarp, networkPrefersDirect, operatorNeedsWarp, operatorPrefersDirect)
	var prewarmStarted atomic.Bool
	var headStartTimer *time.Timer
	startDirectHeadStart := func() {
		if headStartTimer != nil || e.cfg.Warp.Mode != config.WarpModeFallback {
			return
		}
		headStartTimer = time.AfterFunc(d.warpFallbackHeadStartFor(e), func() {
			prewarmStarted.Store(true)
			d.prewarmWarp(e)
		})
	}
	defer func() {
		if headStartTimer != nil {
			headStartTimer.Stop()
		}
	}()
	// Direct-first reconnects prewarm WARP in parallel. A remembered WARP
	// route is different: prepare it before renewing the Guardian pass so a
	// mobile-network recovery does not spend a full direct timeout first.
	if !knownWarp {
		startDirectHeadStart()
	}
	if knownWarp {
		warpReady = d.prewarmWarp(e)
	}
	if e.cfg.Warp.Mode == config.WarpModeAlways {
		e.warpAttempted.Store(true)
		logx.Info("WARP Always: preparing Aether before Guardian pass renewal")
		warpReady = d.prewarmWarp(e)
	}
	var preferredTransport http.RoundTripper
	warpPassAttempted := false
	if e.cfg.Warp.Mode == config.WarpModeAlways {
		if warpErr := d.waitWarpPrewarm(ctx, e, warpReady); warpErr != nil {
			return nil, fmt.Errorf("WARP Always did not become ready before Guardian pass renewal: %w", warpErr)
		}
		e.warpMu.Lock()
		manager := e.warpManager
		e.warpMu.Unlock()
		if manager == nil {
			return nil, errors.New("WARP Always has no ready Aether manager for Guardian pass renewal")
		}
		preferredTransport = controlplane.NewTransport(manager.DialContext)
		warpPassAttempted = true
	}
	if knownWarp {
		if warpErr := d.waitWarpPrewarm(ctx, e, warpReady); warpErr == nil {
			e.warpMu.Lock()
			manager := e.warpManager
			e.warpMu.Unlock()
			if manager != nil {
				preferredTransport = controlplane.NewTransport(manager.DialContext)
				warpPassAttempted = true
				e.warpAttempted.Store(true)
				logx.Info("this network previously needed WARP; renewing the Guardian pass through WARP first")
			}
		} else {
			logx.Warn("remembered WARP route is not ready during reconnect; falling back to Direct-first: %s", logx.Err(warpErr))
			knownWarp = false
			warpReady = nil
			startDirectHeadStart()
		}
	}
	passCtx, cancel := context.WithTimeout(ctx, proxy.PassRenewTimeout)
	auth, pass, _, err := d.pool.AcquirePassForMode(
		passCtx, e.upstream.Guardian, preferredTransport,
		knownWarp || e.cfg.Warp.Mode == config.WarpModeAlways,
		e.cfg.Warp.Mode == config.WarpModeAlways,
	)
	cancel()
	if err != nil && (e.cfg.Warp.Mode == config.WarpModeFallback || e.cfg.Warp.Mode == config.WarpModeAlways) && !warpPassAttempted && warpCanHelp(err) {
		logx.Warn("Guardian pass renewal failed; waiting for automatic WARP startup before retrying direct Guardian access err=%s", logx.Err(err))
		if warpReady == nil {
			warpReady = d.prewarmWarp(e)
		}
		if warpErr := d.waitWarpPrewarm(ctx, e, warpReady); warpErr == nil {
			e.warpMu.Lock()
			manager := e.warpManager
			e.warpMu.Unlock()
			if manager == nil {
				err = errors.New("WARP engine is unavailable for Guardian renewal fallback")
			} else {
				logx.Info("WARP is ready; retrying the Guardian pass renewal through WARP")
				retryCtx, retryCancel := context.WithTimeout(ctx, proxy.PassRenewTimeout)
				transport := controlplane.NewTransport(manager.DialContext)
				auth, pass, err = d.pool.AcquirePassWithTransport(retryCtx, e.upstream.Guardian, transport)
				retryCancel()
				if err == nil {
					warpPassAttempted = true
				e.warpAttempted.Store(true)
				}
			}
			if err != nil {
				logx.Warn("Guardian pass renewal retry after WARP startup failed err=%s", logx.Err(err))
			} else {
				logx.Info("Guardian pass renewal succeeded after WARP startup")
			}
		} else {
			logx.Warn("Guardian pass renewal retry skipped because WARP did not become ready: %s", logx.Err(warpErr))
		}
	}
	if err != nil {
		return nil, err
	}
	if e.upstream.Failover != nil {
		if selected, _ := e.selection(); selected.Addr != "" && selected.Addr != e.upstream.Server.Addr {
			if proxyURL, err := proxy.NormalizeURL(selected.Addr); err == nil {
				e.upstream.Server, e.upstream.ProxyURL = selected, proxyURL
			}
		}
	}
	cfg := e.upstream
	cfg.Transports = e.wakeTransports()
	if e.cfg.Warp.Mode == config.WarpModeAlways && warpReady != nil {
		if err := d.waitWarpPrewarm(ctx, e, warpReady); err != nil {
			return nil, fmt.Errorf("WARP Always did not become ready before Mozilla reconnect: %w", err)
		}
	}
	if err := d.prepareWarp(ctx, e, &cfg); err != nil {
		return nil, err
	}
	d.configureWarpFallback(e, &cfg)
	if knownWarp || warpPassAttempted {
		if warpErr := d.waitWarpPrewarm(ctx, e, warpReady); warpErr == nil {
			e.warpMu.Lock()
			manager := e.warpManager
			e.warpMu.Unlock()
			if manager != nil {
				cfg.DialUpstream = manager.DialContext
				e.warpAttempted.Store(true)
			}
		}
	}
	cfg.Auth, cfg.Pass = auth, pass
	controller, err := proxy.NewController(cfg)
	if err != nil && knownWarp && ctx.Err() == nil {
		directConfig := e.upstream
		directConfig.Auth, directConfig.Pass = auth, pass
		if directController, directErr := proxy.NewController(directConfig); directErr == nil {
			controller, err, cfg = directController, nil, directConfig
			logx.Warn("saved WARP route failed during reconnect; Direct recovered the connection")
		}
	}
	if err == nil && controller != nil && !controller.UsesScopedUpstream() && prewarmStarted.Load() {
		d.stopUnusedWarpPrewarm(e)
	}
	if err == nil && controller != nil && controller.UsesScopedUpstream() && warpPassAttempted && !knownWarp && e.cfg.Warp.Mode == config.WarpModeFallback {
		d.rememberEngineNeedsWarp(e)
	}
	if err != nil && ctx.Err() == nil && e.cfg.Warp.Mode == config.WarpModeFallback {
		if warpReady == nil {
			warpReady = d.prewarmWarp(e)
		}
		if warpErr := d.waitWarpPrewarm(ctx, e, warpReady); warpErr == nil {
			e.warpMu.Lock()
			manager := e.warpManager
			e.warpMu.Unlock()
			warpConfig := cfg
			warpConfig.DialUpstream = manager.DialContext
			e.warpAttempted.Store(true)
			if alternate, warpConnectErr := proxy.NewController(warpConfig); warpConnectErr == nil {
				controller, err = alternate, nil
				d.rememberEngineNeedsWarp(e)
				logx.Info("direct reconnect failed; reconnected through the prewarmed WARP route")
			} else {
				logx.Warn("direct reconnect and WARP fallback failed direct_err=%s warp_err=%s", logx.Err(err), logx.Err(warpConnectErr))
			}
		} else {
			logx.Warn("direct reconnect failed and WARP was not ready: %s", logx.Err(warpErr))
		}
	}
	if err == nil && controller != nil && !controller.UsesScopedUpstream() {
		d.forgetEngineNeedsWarp(e)
	}
	if err != nil {
		if next, ok := cfg.Failover.Failed(cfg.Location, fallbackList(cfg.Fallback), cfg.Server, err); ok {
			e.serverSwitched(next)
		}
		return nil, err
	}
	if e.cfg.Warp.Mode != "" && e.cfg.Warp.Mode != config.WarpModeOff {
		go d.provisionWarp()
	}
	return controller, nil
}

// fallbackList is the stand-ins fallback lists, none without it.
func fallbackList(fallback func() []proxy.Candidate) []proxy.Candidate {
	if fallback == nil {
		return nil
	}
	return fallback()
}

// recommendedFallbackCountries are the locations that stand in for the
// recommended location after those of recommendedFallback's measurements:
// near the exits the recommended location gives from Iran and Europe.
var recommendedFallbackCountries = []string{"NL", "DE", "BE", "FR", "GB", "AT"}

// shouldUseWarpNearbyLocation distinguishes an active WARP-first route from
// a merely prewarmed tunnel. A ready sidecar alone must not change a Direct
// connection's Mozilla location.
func shouldUseWarpNearbyLocation(mode string, knownWarp, tunnelReady bool) bool {
	return mode == config.WarpModeFallback && knownWarp && tunnelReady
}

// warpNearbyLocation chooses a fixed Mozilla location near WARP's
// Cloudflare colo. It deliberately falls back to the established European
// order when the colo is unknown or has no Mozilla location.
func warpNearbyLocation(countries []serverlist.Country, coloCode string) (proxy.Candidate, []proxy.Candidate, string, bool) {
	codes := make([]string, 0, len(recommendedFallbackCountries)+1)
	if colo, ok := warp.ColoOf(coloCode); ok {
		codes = append(codes, colo.Country)
	}
	codes = append(codes, recommendedFallbackCountries...)
	seen := make(map[string]bool, len(codes))
	for _, code := range codes {
		code = strings.ToUpper(strings.TrimSpace(code))
		if code == "" || seen[code] {
			continue
		}
		seen[code] = true
		location := proxy.LocationCandidates(countries, code)
		if len(location) > 0 {
			return location[0], location, code, true
		}
	}
	return proxy.Candidate{}, nil, "", false
}

// recommendedFallbackLocations is how many locations stand in for the
// recommended one: a network that cuts every server's connection should
// not move the upstream around the world.
const recommendedFallbackLocations = 3

// recommendedFallback lists the servers that stand in for the recommended
// location while its single server keeps failing: those of the country its
// traffic left from (the last exit check), then of the fastest locations
// last measured, then of recommendedFallbackCountries, for at most
// recommendedFallbackLocations locations.
func (d *Daemon) recommendedFallback() []proxy.Candidate {
	d.mu.Lock()
	countries := d.countries
	var codes []string
	if d.exit != nil {
		codes = append(codes, d.exit.CountryCode)
	}
	for _, p := range d.pings {
		if p.OK() && !p.Recommended {
			codes = append(codes, p.Code)
		}
	}
	d.mu.Unlock()
	codes = append(codes, recommendedFallbackCountries...)

	var out []proxy.Candidate
	seen := make(map[string]bool)
	locations := 0
	for _, code := range codes {
		code = strings.ToUpper(strings.TrimSpace(code))
		if len(code) != 2 || code == serverlist.RecommendedCountryCode || seen[code] {
			continue
		}
		seen[code] = true
		servers := proxy.LocationCandidates(countries, code)
		if len(servers) == 0 {
			continue
		}
		out = append(out, servers...)
		if locations++; locations == recommendedFallbackLocations {
			break
		}
	}
	return out
}

// serverSwitched makes next, where the failover moved the upstream, the
// engine's server: the status shows it and the next wake connects to it
// (reconnectEngine).
func (e *proxyEngine) serverSwitched(next proxy.Candidate) {
	e.idle.mu.Lock()
	e.selected, e.selectionSource = next, "server_failover"
	e.idle.mu.Unlock()
}

// updateWarpUDP activates the per-engine Aether UDP route only while the
// controller actually uses the scoped WARP upstream. A prewarmed fallback
// must not carry UDP while Direct is still active.
func (d *Daemon) updateWarpUDP(engine *proxyEngine, controller *proxy.Controller) {
	if engine == nil || engine.routed == nil {
		return
	}
	warpOnly := engine.warpOnly
	if controller != nil && (controller.UsesScopedUpstream() || warpOnly) {
		engine.warpMu.Lock()
		manager := engine.warpManager
		engine.warpMu.Unlock()
		if manager != nil && manager.Running() && manager.Endpoint() != "" {
			active := func() bool {
				if engine.currentController() != controller {
					return false
				}
				if !warpOnly && !controller.UsesScopedUpstream() {
					return false
				}
				engine.warpMu.Lock()
				current := engine.warpManager
				engine.warpMu.Unlock()
				return current == manager && current.Running() && current.Endpoint() != ""
			}
			engine.routed.SetWarpDial(manager.DialContext)
			engine.routed.SetWarpOtherPorts(d.config().Routing.WarpOtherPorts)
			// WARP-only has no Mozilla UDP path: every non-Direct,
			// non-Blocked UDP destination is carried by Aether.
			engine.routed.SetWarpUDP(d.warpUDPOpener(engine), warpOnly, active)
			return
		}
	}
	engine.routed.SetWarpDial(nil)
	engine.routed.SetWarpOtherPorts(d.config().Routing.WarpOtherPorts)
	engine.routed.SetWarpUDP(nil, false)
}
// runController makes controller the engine's upstream and starts its
// renewal and quota loops. It returns false, closing controller, when the
// engine has stopped meanwhile.
func (d *Daemon) runController(engine *proxyEngine, controller *proxy.Controller) bool {
	// Set before the loops start, which may rebuild the session.
	controller.OnSessionRebuilt = func() {
		if engine.currentController() == controller && d.currentEngine() == engine {
			if engine.cfg.Warp.Mode == config.WarpModeFallback && controller.UsesScopedUpstream() {
				// Match Arman's NetworkNote(false): only a complete replacement
				// Mozilla session proves this network actually needs WARP.
				d.rememberEngineNeedsWarp(engine)
			}
			d.updateWarpUDP(engine, controller)
			d.autoTest(engine, "session rebuilt")
		}
	}
	controller.OnServerSwitched = engine.serverSwitched
	engine.idle.mu.Lock()
	if engine.idle.stopped {
		engine.idle.mu.Unlock()
		_ = controller.Close()
		return false
	}
	engine.controller = controller
	engine.lastController.Store(controller)
	engine.idle.sleeping = time.Time{}
	engine.idle.wakeErr, engine.idle.wakeCode, engine.idle.wakeFailedAt = nil, "", time.Time{}
	engine.idle.wakeRetryAt, engine.idle.wakeFailures, engine.idle.wakeLasting = time.Time{}, 0, false
	engine.idle.mu.Unlock()
	d.updateWarpUDP(engine, controller)
	d.startWarpPathWatch(engine)
	go controller.RunRenewalLoop()
	go controller.RunQuotaMonitorLoop()
	// The startup routing update may have run while the engine was asleep,
	// when GitHub could only be reached directly. Retry now that Mozilla's
	// controller is ready, so filtered list hosts can use the VPN tunnel.
	d.wakeRouting()
	return true
}

// stop closes the listener and the upstream sessions; open tunnels end.
// A wake that finishes afterwards closes its controller (runController).
func (e *proxyEngine) stop(preserveWarp bool) *warp.Manager {
	_ = e.listener.Close()
	e.idle.mu.Lock()
	e.idle.stopped = true
	c := e.controller
	e.controller = nil
	e.idle.mu.Unlock()
	if c != nil {
		_ = c.Close()
	} else if err := proxy.WriteIdleStatus(e.statusFile, proxy.StatusClosed); err != nil {
		logx.Warn("writing status file failed path=%s err=%s", e.statusFile, logx.Err(err))
	}
	e.routed.Close()
	e.warpMu.Lock()
	warpManager := e.warpManager
	cancelWarpStart := e.warpStartCancel
	warpStartDone := e.warpStartDone
	if cancelWarpStart != nil && !preserveWarp {
		cancelWarpStart()
	}
	e.warpMu.Unlock()
	if warpStartDone != nil {
		<-warpStartDone
	}
	if preserveWarp && warpManager != nil && warpManager.Running() {
		logx.Info("keeping the ready WARP engine across a proxy location restart")
		return warpManager
	}
	if warpManager != nil {
		if err := warpManager.Stop(); err != nil && !errors.Is(err, warp.ErrNotRunning) {
			logx.Warn("stopping WARP engine failed: %s", logx.Err(err))
		}
	}
	return nil
}

// refreshLocations fetches and filters the server list (unless an exact
// server is configured) and keeps it for the dashboard's location choices.
func (d *Daemon) refreshLocations(cfg config.Config) []serverlist.Country {
	if strings.TrimSpace(cfg.Proxy.Server) != "" {
		return nil
	}
	// The Firefox version the records are evaluated for is looked up
	// while the list downloads.
	version := make(chan string, 1)
	go func() { version <- d.firefoxVersion() }()
	ctx, cancel := context.WithTimeout(context.Background(), proxy.APIRequestTimeout)
	countries, err := serverlist.Fetch(ctx)
	cancel()
	if err == nil && len(countries) > 0 {
		if err := serverlist.SaveCache(d.paths.ServerList, countries); err != nil {
			logx.Warn("saving the server list failed err=%s", logx.Err(err))
		}
	} else {
		// The list changes rarely: the last one fetched does.
		logx.Warn("fetching server list failed: %v", err)
		if cached, savedAt, cacheErr := serverlist.LoadCache(d.paths.ServerList); cacheErr == nil {
			logx.Info("using the server list saved %s", savedAt.Local().Format("2006-01-02 15:04"))
			countries = cached
		}
	}
	var dropped []serverlist.FilteredRecord
	countries, dropped = serverlist.Filter(countries, serverlist.Environment{FirefoxVersion: <-version})
	for _, record := range dropped {
		logx.Debug("server-list record skipped country_code=%s filter=%q reason=%s", record.Code, record.Expression, record.Reason)
	}
	if len(countries) > 0 {
		d.mu.Lock()
		d.countries = countries
		d.mu.Unlock()
	}
	return countries
}

// latestFirefoxVersion fetches the newest Firefox version; tests replace it.
var latestFirefoxVersion = serverlist.LatestFirefoxVersion

// knownFirefoxVersion returns the version the server list was last
// evaluated for, without fetching.
func (d *Daemon) knownFirefoxVersion() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.ffVersion == "" {
		return serverlist.DefaultFirefoxVersion
	}
	return d.ffVersion
}

// firefoxVersionRefresh is how long a fetched Firefox version is used.
const firefoxVersionRefresh = 12 * time.Hour

// firefoxVersion returns the newest Firefox version, fetched from Mozilla
// and refreshed twice a day, so version-gated server-list records apply as
// they do for current Firefox. Without a fetch it keeps the last value, or
// serverlist.DefaultFirefoxVersion.
func (d *Daemon) firefoxVersion() string {
	d.mu.Lock()
	version, at := d.ffVersion, d.ffVersionAt
	d.mu.Unlock()
	if version != "" && time.Since(at) < firefoxVersionRefresh {
		return version
	}
	ctx, cancel := context.WithTimeout(context.Background(), proxy.APIRequestTimeout)
	latest, err := latestFirefoxVersion(ctx)
	cancel()
	switch {
	case err == nil:
		if latest != version {
			logx.Info("server list evaluated for Firefox %s (latest)", latest)
		}
		version = latest
	case version == "":
		logx.Warn("reading the latest Firefox version failed; using %s err=%s", serverlist.DefaultFirefoxVersion, logx.Err(err))
		version = serverlist.DefaultFirefoxVersion
	default:
		logx.Debug("reading the latest Firefox version failed; keeping %s err=%s", version, logx.Err(err))
	}
	d.mu.Lock()
	d.ffVersion, d.ffVersionAt = version, time.Now()
	d.mu.Unlock()
	return version
}

// engineTransport is proxy.transport, or "h2" for HTTP/3 through an
// upstream proxy: a SOCKS5 connection is TCP, and QUIC is not.
func engineTransport(cfg config.Config) string {
	if cfg.Network.UpstreamProxyInUse() != "" && cfg.Proxy.Transport == "h3" {
		return "h2"
	}
	return cfg.Proxy.Transport
}

// currentTransport is the transport the engine uses: proxy.transport, or
// "h2" after HTTP/3 did not connect.
func (e *proxyEngine) currentTransport() string {
	if e.warpOnly { return "warp" }
	if c := e.lastController.Load(); c != nil { return c.Transport() }
	return e.transport
}

// wakeTransports preserves the last successful/fallback transport across idle sleeps.
func (e *proxyEngine) wakeTransports() []string {
	if c := e.lastController.Load(); c != nil { return c.Transports() }
	return proxy.TransportOrder(e.transport)
}

// resetTransport restores the configured preference after a network change.
func (e *proxyEngine) resetTransport() {
	if c := e.lastController.Load(); c != nil { c.ResetTransport() }
}
