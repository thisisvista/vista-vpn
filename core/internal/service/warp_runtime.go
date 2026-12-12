package service

import (
	"context"
	"errors"
	"fmt"
	"net"
	"path/filepath"

	"github.com/thisisvista/vista-vpn/core/internal/config"
	"github.com/thisisvista/vista-vpn/core/internal/logx"
	"github.com/thisisvista/vista-vpn/core/internal/netstate"
	"github.com/thisisvista/vista-vpn/core/internal/proxy"
	"github.com/thisisvista/vista-vpn/core/internal/tun"
	"github.com/thisisvista/vista-vpn/core/internal/warp"
)

// WarpStatus is a sanitized view of the optional WARP sidecar. It never
// includes endpoint credentials, identity paths, or raw engine logs.
type WarpStatus struct {
	Mode   string `json:"mode"`
	State  string `json:"state"`
	Ready  bool   `json:"ready"`
	Active  bool   `json:"active"`
	Gateway string `json:"gateway,omitempty"`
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
		Ready: ready, Active: active,
	}
	if manager != nil {
		info := manager.Info()
		status.Gateway, status.Exit = info.Gateway, info.Exit
		status.Colo, status.Latency = info.Colo, info.Latency
	}
	return status
}

// prepareWarp configures the Aether sidecar for WARP Always and scopes
// Mozilla's upstream dials to its loopback SOCKS5 endpoint. Guardian and
// control-plane requests keep using the existing resolver. Fallback is
// prewarmed separately and is selected only after the direct route fails.
func warpOptions(w config.Warp, upstreamURL string) warp.Options {
	scan := w.Scan
	if scan == "" {
		scan = "balanced"
	}
	return warp.Options{
		ScanMode: scan, UpstreamURL: upstreamURL, SNI: w.SNI, IP: w.IP,
		Endpoint: w.Endpoint, MTU: w.MTU, Transport: w.Transport, Noize: w.Noize,
		Fingerprint: w.Fingerprint, Way: w.Way,
	}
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
	e.warpMu.Lock()
	defer e.warpMu.Unlock()
	e.idle.mu.Lock()
	stopped := e.idle.stopped
	e.idle.mu.Unlock()
	if stopped {
		return errors.New("cannot start WARP engine after proxy engine stopped")
	}
	if e.warpManager == nil {
		e.warpManager = warp.New(d.aetherBinaryPath, filepath.Join(d.paths.Dir, "warp"))
	}
	warpManager := e.warpManager
	warpManager.SetNetworkAvailable(netstate.Connected())
	if !warpManager.Running() {
		options := warpOptions(e.cfg.Warp, upstreamURL)
		if options.Way == "" {
			options.PreferredWay = d.rememberedCurrentNetworkWarpWay()
			options.PreferredGateways = d.rememberedCurrentNetworkWarpGateways()
			if key, detectErr := detectNetworkOperatorKey(ctx); detectErr == nil {
				options.OperatorKey = key
				options.PreferredSNI = d.rememberedOperatorSNI(key)
			} else { logx.Debug("WARP operator detection unavailable: %s", logx.Err(detectErr)) }
		}
		options.OnReady = func(way string, info warp.Info) {
			d.rememberCurrentNetworkWarpSession(way, info, options.Way == "")
			if options.OperatorKey != "" && options.SNI == "" { d.rememberOperatorSNI(options.OperatorKey, info.SNI) }
		}
		if _, err := warpManager.Start(ctx, options); err != nil {
			e.warpStartErr = err
			return fmt.Errorf("starting WARP engine: %w", err)
		}
	}
	e.warpStartErr = nil
	upstream.DialUpstream = warpManager.DialContext
	// The scoped TCP dialer is TCP-only, so Mozilla's TCP sessions use H2.
	// UDP uses the separate local SOCKS5 UDP ASSOCIATE route below.
	upstream.UseH3 = false
	e.transport = "h2"
	logx.Info("WARP Always is ready; Mozilla upstream uses the loopback Aether route")
	return nil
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
				if key, detectErr := detectNetworkOperatorKey(startCtx); detectErr == nil {
					options.OperatorKey = key
					options.PreferredSNI = d.rememberedOperatorSNI(key)
				} else { logx.Debug("WARP operator detection unavailable: %s", logx.Err(detectErr)) }
			}
			options.OnReady = func(way string, info warp.Info) {
				d.rememberCurrentNetworkWarpSession(way, info, options.Way == "")
				if options.OperatorKey != "" && options.SNI == "" { d.rememberOperatorSNI(options.OperatorKey, info.SNI) }
			}
			_, err = manager.Start(startCtx, options)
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
	defer e.warpMu.Unlock()
	if e.warpStartErr != nil {
		return e.warpStartErr
	}
	if e.warpManager == nil || !e.warpManager.Running() {
		return errors.New("WARP engine is not running after prewarm")
	}
	return nil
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
	if err := t.assoc.Send(t.target, p); errors.Is(err, net.ErrClosed) {
		return err
	}
	return nil
}

func (t *warpUDPTunnel) Close() error {
	t.assoc.Close()
	return nil
}
