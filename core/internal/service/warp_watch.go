package service

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/thisisvista/vista-vpn/core/internal/config"
	"github.com/thisisvista/vista-vpn/core/internal/egress"
	"github.com/thisisvista/vista-vpn/core/internal/logx"
	"github.com/thisisvista/vista-vpn/core/internal/proxy"
)

const (
	warpPathCheckEvery = 30 * time.Second
	warpPathCheckLimit = 8 * time.Second
	warpPathFailuresBeforeRestart = 3
	directPathCheckEvery = 30 * time.Minute
	directPathCheckLimit = 8 * time.Second
)

// startWarpPathWatch starts one watcher for a fallback-mode engine. It checks
// the actual Cloudflare data path through WARP and periodically checks whether
// Mozilla is reachable directly again. It never changes ordinary latency tests.
func (d *Daemon) startWarpPathWatch(e *proxyEngine) {
	if e == nil || e.cfg.Warp.Mode != "fallback" || !e.warpWatchStarted.CompareAndSwap(false, true) {
		return
	}
	go d.watchWarpFallback(e)
}

func (d *Daemon) watchWarpFallback(e *proxyEngine) {
	warpTicker := time.NewTicker(warpPathCheckEvery)
	directTicker := time.NewTicker(directPathCheckEvery)
	defer warpTicker.Stop()
	defer directTicker.Stop()

	warpFailures := 0
	for {
		select {
		case <-d.stop:
			return
		case <-warpTicker.C:
		case <-directTicker.C:
			if d.currentEngine() != e {
				return
			}
			controller := e.currentController()
			if controller == nil || !controller.UsesScopedUpstream() {
				continue
			}
			server, _ := e.selection()
			if server.Addr == "" || !directMozillaReaches(server.Addr) {
				continue
			}
			if d.currentEngine() != e || e.currentController() != controller {
				return
			}
			e.warpMu.Lock()
			manager := e.warpManager
			e.warpMu.Unlock()
			if manager == nil || !manager.Running() {
				continue
			}
			if err := controller.Reconnect(); err != nil {
				controller.SetUpstreamDialer(manager.DialContext)
				logx.Warn("direct Mozilla path recovered, but switching back from WARP failed: %s", logx.Err(err))
				continue
			}
			if d.currentEngine() != e || e.currentController() != controller {
				return
			}
			d.forgetCurrentNetworkNeedsWarp()
			e.fellBackToH2.Store(false)
			d.updateWarpUDP(e, controller)
			warpFailures = 0
			logx.Info("Mozilla is reachable directly again; restored the Direct route")
			continue
		}

		if d.currentEngine() != e {
			return
		}
		controller := e.currentController()
		if controller == nil || !controller.UsesScopedUpstream() {
			warpFailures = 0
			continue
		}
		e.warpMu.Lock()
		manager := e.warpManager
		e.warpMu.Unlock()
		if manager == nil || !manager.Running() || !manager.TunnelReady() {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), warpPathCheckLimit)
		err := checkCloudflareWarpPath(ctx, manager)
		cancel()
		if err == nil {
			warpFailures = 0
			continue
		}
		warpFailures++
		logx.Warn("WARP data-path health check failed failures=%d/%d err=%s", warpFailures, warpPathFailuresBeforeRestart, logx.Err(err))
		if warpFailures >= warpPathFailuresBeforeRestart {
			if manager.RestartAfterHealthFailure() {
				logx.Warn("WARP data path stayed unhealthy; requested supervised Aether restart")
			}
			warpFailures = 0
		}
	}
}

// startWarpOnlyPathWatch checks WARP's real data path without attempting
// a Direct recovery: WARP-only mode intentionally does not use Mozilla.
func (d *Daemon) startWarpOnlyPathWatch(e *proxyEngine) {
	if e == nil || e.cfg.Warp.Mode != config.WarpModeOnly || !e.warpWatchStarted.CompareAndSwap(false, true) {
		return
	}
	go d.watchWarpOnlyPath(e)
}

func (d *Daemon) watchWarpOnlyPath(e *proxyEngine) {
	ticker := time.NewTicker(warpPathCheckEvery)
	defer ticker.Stop()
	failures := 0
	for {
		select {
		case <-d.stop:
			return
		case <-ticker.C:
		}
		if d.currentEngine() != e {
			return
		}
		e.warpMu.Lock()
		manager := e.warpManager
		e.warpMu.Unlock()
		if manager == nil || !manager.Running() || !manager.TunnelReady() {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), warpPathCheckLimit)
		err := checkCloudflareWarpPath(ctx, manager)
		cancel()
		if err == nil {
			failures = 0
			continue
		}
		failures++
		logx.Warn("WARP-only data-path health check failed failures=%d/%d err=%s", failures, warpPathFailuresBeforeRestart, logx.Err(err))
		if failures >= warpPathFailuresBeforeRestart {
			if manager.RestartAfterHealthFailure() {
				logx.Warn("WARP-only data path stayed unhealthy; requested supervised Aether restart")
			}
			failures = 0
		}
	}
}

// checkCloudflareWarpPath verifies that HTTPS traffic actually exits through
// Cloudflare WARP, rather than merely checking that the local SOCKS port exists.
func checkCloudflareWarpPath(ctx context.Context, manager interface {
	DialContext(context.Context, string, string) (net.Conn, error)
}) error {
	transport := &http.Transport{
		DialContext: manager.DialContext,
		TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout: 5 * time.Second,
		ResponseHeaderTimeout: 5 * time.Second,
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport, Timeout: warpPathCheckLimit}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://www.cloudflare.com/cdn-cgi/trace", nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return errors.New("Cloudflare trace returned a non-success status")
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if err != nil {
		return err
	}
	if !cloudflareTraceConfirmsWarp(string(body)) {
		return errors.New("Cloudflare trace did not confirm a WARP exit")
	}
	return nil
}

func cloudflareTraceConfirmsWarp(body string) bool {
	for _, line := range strings.Split(body, "\n") {
		if line == "warp=on" || line == "warp=plus" {
			return true
		}
	}
	return false
}

// directMozillaReaches performs a TLS handshake directly, outside both the
// VPN and WARP. It is intentionally separate from location-latency testing.
var directMozillaReaches = func(addr string) bool {
	target, err := proxy.NormalizeURL(addr)
	if err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), directPathCheckLimit)
	defer cancel()
	raw, err := egress.ClientDialer(0).DialContext(ctx, "tcp", target.Host)
	if err != nil {
		return false
	}
	defer raw.Close()
	conn := tls.Client(raw, &tls.Config{ServerName: target.Hostname(), NextProtos: []string{"h2"}})
	return conn.HandshakeContext(ctx) == nil
}
