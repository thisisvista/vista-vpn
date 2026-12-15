package service

import (
	"context"
	"net/url"
	"path/filepath"
	"sync"
	"time"

	"github.com/thisisvista/vista-vpn/core/internal/config"
	"github.com/thisisvista/vista-vpn/core/internal/logx"
	"github.com/thisisvista/vista-vpn/core/internal/warp"
)

const (
	warpProvisionTimeout = 2 * time.Minute
	warpProvisionRetry   = time.Hour
)

type warpProvision struct {
	running sync.Mutex
	mu      sync.Mutex
	cancel  context.CancelFunc
	last    time.Time
}

// provisionWarp registers the MASQUE identity after Mozilla connectivity has
// been verified, while the working local proxy can still carry registration.
func (d *Daemon) provisionWarp() {
	cfg := d.config()
	if cfg.Warp.Mode == "" || cfg.Warp.Mode == config.WarpModeOff || d.aetherBinaryPath == "" {
		return
	}
	dir := filepath.Join(d.paths.Dir, "warp")
	if warp.HasIdentity(dir) {
		return
	}
	engine := d.currentEngine()
	if engine == nil {
		return
	}
	engine.warpMu.Lock()
	manager := engine.warpManager
	running := manager != nil && manager.Running()
	engine.warpMu.Unlock()
	if running {
		return
	}

	p := &d.warpProvision
	if !p.running.TryLock() {
		return
	}
	defer p.running.Unlock()
	p.mu.Lock()
	if time.Since(p.last) < warpProvisionRetry {
		p.mu.Unlock()
		return
	}
	p.last = time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), warpProvisionTimeout)
	p.cancel = cancel
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		p.cancel = nil
		p.mu.Unlock()
		cancel()
	}()

	route, err := warp.RegisterWithFallback(ctx, d.aetherBinaryPath, dir, d.proxyURL())
	switch {
	case err == nil:
		logx.Info("WARP: MASQUE identity registered ahead of time route=%s", route)
	case ctx.Err() == context.Canceled:
		logx.Info("WARP: ahead-of-time registration stopped because the engine is starting")
	default:
		logx.Warn("WARP: ahead-of-time registration failed; it can retry in %s err=%s", warpProvisionRetry, logx.Err(err))
	}
}

// stopWarpProvision prevents registration from racing with the live Aether
// engine. It cancels and waits for any in-flight registration.
func (d *Daemon) stopWarpProvision() {
	p := &d.warpProvision
	p.mu.Lock()
	if p.cancel != nil {
		p.cancel()
	}
	p.mu.Unlock()
	p.running.Lock()
	p.running.Unlock()
}

// proxyURL returns Vista's local SOCKS5 listener, including its optional
// authentication, for Aether's registration traffic.
func (d *Daemon) proxyURL() string {
	engine := d.currentEngine()
	if engine == nil || engine.listener == nil {
		return ""
	}
	cfg := d.config()
	u := url.URL{Scheme: "socks5", Host: engine.listener.Addr().String()}
	if cfg.Proxy.Username != "" {
		u.User = url.UserPassword(cfg.Proxy.Username, cfg.Proxy.Password)
	}
	return u.String()
}
