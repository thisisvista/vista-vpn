package service

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/thisisvista/vista-vpn/core/internal/config"
	"github.com/thisisvista/vista-vpn/core/internal/logx"
	"github.com/thisisvista/vista-vpn/core/internal/proxy"
	"github.com/thisisvista/vista-vpn/core/internal/warp"
)

// prepareWarp starts the optional Aether sidecar for WARP Always and scopes
// Mozilla's upstream dials to its loopback SOCKS5 endpoint. Guardian and
// control-plane requests keep using the existing resolver. Fallback remains
// deliberately unavailable until direct-first retry and recovery are wired.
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
	if !warpManager.Running() {
		if _, err := warpManager.Start(ctx, warp.Options{
			ScanMode:    "balanced",
			UpstreamURL: upstreamURL,
		}); err != nil {
			return fmt.Errorf("starting WARP engine: %w", err)
		}
	}
	upstream.DialUpstream = warpManager.DialContext
	// Aether's local SOCKS5 route is TCP-only; never try QUIC/H3 through it.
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
	startCtx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	e.warpStartCancel, e.warpStartDone, e.warpStartErr = cancel, done, nil
	e.warpMu.Unlock()

	go func() {
		upstreamURL, err := aetherUpstreamURL(e.cfg.Network)
		if err == nil {
			_, err = manager.Start(startCtx, warp.Options{
				ScanMode:    "balanced",
				UpstreamURL: upstreamURL,
			})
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
