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
		return errors.New("WARP Fallback is not available in this build yet")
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
