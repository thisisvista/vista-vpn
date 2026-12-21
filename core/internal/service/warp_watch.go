package service

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/thisisvista/vista-vpn/core/internal/config"
	"github.com/thisisvista/vista-vpn/core/internal/egress"
	"github.com/thisisvista/vista-vpn/core/internal/logx"
	"github.com/thisisvista/vista-vpn/core/internal/proxy"
	"golang.org/x/net/http2"
)

const (
	pathStrikes = 3
	pathWindow = 2 * time.Minute
	pathActSpacing = 2 * time.Minute
	warpCheckWait = 10 * time.Second
	warpCheckFresh = time.Minute

	warpPathCheckEvery = 30 * time.Second
	warpPathCheckLimit = 8 * time.Second
	warpPathFailuresBeforeRestart = 3
	// WARP Only has no alternate route, so detect a lost Aether data plane sooner.
	warpOnlyPathCheckEvery = 10 * time.Second
	warpOnlyPathCheckLimit = 6 * time.Second
	warpOnlyPathFailuresBeforeRestart = 2
	directPathCheckEvery = 30 * time.Minute
	directPathCheckLimit = 8 * time.Second
)

type pathWatch struct {
	mu sync.Mutex
	fails []time.Time
	checking bool
	warpOK time.Time
	changed time.Time
}

// noteDirectFailure records one direct-path strike and reports when the threshold is reached.
func (w *pathWatch) noteDirectFailure(now time.Time) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	recent := w.fails[:0]
	for _, at := range w.fails { if now.Sub(at) < pathWindow { recent = append(recent, at) } }
	w.fails = append(recent, now)
	if len(w.fails) < pathStrikes || now.Sub(w.changed) < pathActSpacing { return false }
	w.fails, w.changed = nil, now
	return true
}
// warpTunnelReadyForServerBlame reports whether a failed Mozilla session can
// be counted against its server while the request route is scoped through WARP.
// TunnelReady is atomic and is cleared as soon as the tunnel drops. Avoid
// Manager.Running here: Start holds the manager mutex while waiting for a
// replacement tunnel, and request failure handling must not block on it.
func warpTunnelReadyForServerBlame(managerPresent, tunnelReady bool) bool {
	return managerPresent && tunnelReady
}

// blameServer prevents server failover from penalizing Mozilla when the active network path failed.
func (d *Daemon) blameServer(err error) bool {
	engine := d.currentEngine()
	if engine == nil { return true }
	mode := engine.cfg.Warp.Mode
	controller := engine.currentController()
	viaWarp := controller != nil && controller.UsesScopedUpstream()
	if !viaWarp && mode == config.WarpModeAlways {
		engine.warpMu.Lock(); manager := engine.warpManager; engine.warpMu.Unlock()
		viaWarp = manager != nil && manager.TunnelReady()
	}
	if !viaWarp && (mode != config.WarpModeFallback || d.aetherBinaryPath == "") { return true }
	if viaWarp {
		engine.warpMu.Lock()
		manager := engine.warpManager
		engine.warpMu.Unlock()
		if !warpTunnelReadyForServerBlame(manager != nil, manager != nil && manager.TunnelReady()) {
			// A failure from a scoped WARP route while Aether is reconnecting
			// is not evidence against the Mozilla server. Do not accumulate
			// server strikes during this known-unready interval.
			return false
		}
	}
	now := time.Now()
	w := &d.pathWatch
	w.mu.Lock()
	if viaWarp {
		if now.Sub(w.warpOK) < warpCheckFresh { w.mu.Unlock(); return true }
		if !w.checking && now.Sub(w.changed) >= pathActSpacing {
			w.checking = true
			go d.checkWarpPathForFailover(engine)
		}
		w.mu.Unlock()
		return false
	}
	w.mu.Unlock()
	if !w.noteDirectFailure(now) { return true }
	server, _ := engine.selection()
	if !directPathFailureConfirmed(server.Addr) {
		// Three failed tunnels can come from one dead HTTP/2 session while
		// the physical Direct route is still usable. Confirm the route with
		// a fresh HTTP/2 connection before dropping every active client tunnel.
		logx.Warn("Mozilla upstream session failed repeatedly, but a fresh Direct HTTP/2 probe still succeeds; keeping Direct and treating this as a session/server failure")
		return true
	}
	logx.Warn("Mozilla direct path failed %d times within %s and a fresh HTTP/2 probe failed; rebuilding through the fallback route", pathStrikes, pathWindow)
	go d.rebuildAfterDirectPathStrikes(engine)
	return false
}

func (d *Daemon) rebuildAfterDirectPathStrikes(engine *proxyEngine) {
	if engine == nil || d.currentEngine() != engine {
		return
	}
	controller := engine.currentController()
	if controller == nil || controller.UsesScopedUpstream() {
		return
	}

	// Match Arman's changeWay(false): restart the connection decision
	// without inventing a WARP preference from failures alone. An existing
	// confirmed WARP preference is retained; otherwise Direct gets its normal
	// head start and WARP is prewarmed beside it before fallback.

	if d.currentEngine() != engine {
		return
	}
	// Match Arman's route-change behavior: close the failed upstream even
	// when browser tunnels still hold references. Those tunnels must end so
	// the next request can wake a fresh Direct/WARP decision; waiting for
	// every long-lived connection can otherwise leave Automatic stuck.
	engine.idle.wakeMu.Lock()
	dropped := engine.dropController(controller)
	if dropped {
		engine.connected = false
		engine.wakeAgainNow()
	}
	engine.idle.wakeMu.Unlock()
	if !dropped {
		return
	}

	_, release, err := d.useController(engine, wakeForTest)
	if err != nil {
		logx.Warn("rebuilding after Direct-path strikes through WARP failed: %s", logx.Err(err))
		return
	}
	release()
	d.autoTest(engine, "Direct path failed; switched to WARP")
}

func (d *Daemon) checkWarpPathForFailover(engine *proxyEngine) {
	defer func() { d.pathWatch.mu.Lock(); d.pathWatch.checking = false; d.pathWatch.mu.Unlock() }()
	if engine == nil || d.currentEngine() != engine { return }
	engine.warpMu.Lock(); manager := engine.warpManager; engine.warpMu.Unlock()
	if manager == nil || !manager.Running() || !manager.TunnelReady() { return }
	ctx, cancel := context.WithTimeout(context.Background(), warpCheckWait)
	err := checkCloudflareWarpPath(ctx, manager)
	cancel()
	if err == nil {
		d.pathWatch.mu.Lock(); d.pathWatch.warpOK = time.Now(); d.pathWatch.mu.Unlock()
		logx.Info("WARP path check succeeded; Mozilla server failure can be evaluated normally")
		return
	}
	d.pathWatch.mu.Lock(); d.pathWatch.changed = time.Now(); d.pathWatch.mu.Unlock()
	logx.Warn("WARP path check failed; restarting WARP and rebuilding the upstream route: %s", logx.Err(err))
	controller := engine.currentController()
	if manager.RestartAfterHealthFailure() && controller != nil {
		go d.rebuildAfterWarpPathFailure(engine, controller)
	}
}
}

// rebuildAfterWarpPathFailure drops a controller that is still pinned to a
// failed WARP SOCKS route. The next wake makes a fresh Direct/WARP decision,
// rather than continuing to send every Mozilla request into a dead tunnel.
func (d *Daemon) rebuildAfterWarpPathFailure(engine *proxyEngine, expected *proxy.Controller) {
	if engine == nil || expected == nil || d.currentEngine() != engine ||
		engine.currentController() != expected || !expected.UsesScopedUpstream() {
		return
	}
	engine.idle.wakeMu.Lock()
	dropped := engine.dropController(expected)
	if dropped {
		engine.connected = false
		engine.wakeAgainNow()
	}
	engine.idle.wakeMu.Unlock()
	if !dropped || d.currentEngine() != engine {
		return
	}
	_, release, err := d.useController(engine, wakeForTest)
	if err != nil {
		logx.Warn("rebuilding after WARP path failure failed: %s", logx.Err(err))
		return
	}
	release()
	d.autoTest(engine, "WARP path failed; upstream route rebuilt")
}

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
			// A direct probe started on one physical network must never
			// clear the WARP requirement learned on a different network.
			// The callback may arrive while the TLS probe is in flight.
			networkChange := d.networkChanges.Load()
			server, _ := e.selection()
			if server.Addr == "" || !directMozillaReaches(server.Addr) {
				continue
			}
			if d.networkChanges.Load() != networkChange {
				return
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
			// Match Arman's recovery policy: keep the current WARP session
			// intact, clear the remembered WARP requirement, and mark the next
			// connection as Direct-first with an immediate WARP prewarm.
			d.forgetEngineNeedsWarp(e)
			d.noteDirectWarpRecovery(e)
			warpFailures = 0
			logx.Info("Mozilla is reachable directly again; keeping WARP for this session and preparing immediate WARP prewarm on the next Direct-first connection")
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
		if manager == nil {
			warpFailures = 0
			continue
		}
		ready := manager.Running() && manager.TunnelReady()
		var healthErr error
		if !ready {
			healthErr = errors.New("Aether MASQUE tunnel is not ready")
		} else {
			ctx, cancel := context.WithTimeout(context.Background(), warpPathCheckLimit)
			healthErr = checkCloudflareWarpPath(ctx, manager)
			cancel()
		}
		warpFailures, restart := nextWarpPathHealthFailure(ready, healthErr, warpFailures, warpPathFailuresBeforeRestart)
		if healthErr == nil && ready {
			continue
		}
		logx.Warn("WARP data-path health check failed failures=%d/%d err=%s", warpFailures, warpPathFailuresBeforeRestart, logx.Err(healthErr))
		if restart {
			if manager.RestartAfterHealthFailure() {
				logx.Warn("WARP data path stayed unhealthy; restarting Aether and rebuilding the upstream route")
				go d.rebuildAfterWarpPathFailure(e, controller)
			}
			warpFailures = 0
		}
	}
}

// startWarpOnlyPathWatch checks WARP's real data path without attempting
// a Direct recovery: WARP-only mode intentionally does not use Mozilla.
func (d *Daemon) startWarpOnlyPathWatch(e *proxyEngine) {
	if e == nil || !e.warpOnly || !e.warpWatchStarted.CompareAndSwap(false, true) {
		return
	}
	go d.watchWarpOnlyPath(e)
}

func (d *Daemon) watchWarpOnlyPath(e *proxyEngine) {
	ticker := time.NewTicker(warpOnlyPathCheckEvery)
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
		if manager == nil || !manager.Running() {
			failures = 0
			continue
		}

		// Aether clears TunnelReady as soon as its MASQUE tunnel drops. Do not
		// skip this state: the child can remain alive while its data plane is
		// stuck in an internal reconnect loop.
		ready := manager.TunnelReady()
		var healthErr error
		if !ready {
			healthErr = errors.New("Aether tunnel is not ready")
		} else {
			ctx, cancel := context.WithTimeout(context.Background(), warpOnlyPathCheckLimit)
			healthErr = checkCloudflareWarpPath(ctx, manager)
			cancel()
		}
		failures, restart := nextWarpOnlyHealthFailure(ready, healthErr, failures)
		if healthErr == nil && ready {
			continue
		}
		logx.Warn("WARP-only data-path health check failed failures=%d/%d err=%s", failures, warpOnlyPathFailuresBeforeRestart, logx.Err(healthErr))
		if restart {
			if manager.RestartAfterHealthFailure() {
				logx.Warn("WARP-only data path stayed unhealthy; requested supervised Aether restart")
			}
			failures = 0
		}
	}
}

// nextWarpPathHealthFailure applies a consecutive-failure policy to the
// WARP data path. A live child without a ready MASQUE tunnel is unhealthy.
func nextWarpPathHealthFailure(ready bool, healthErr error, failures, threshold int) (int, bool) {
	if ready && healthErr == nil {
		return 0, false
	}
	failures++
	return failures, failures >= threshold
}

// nextWarpOnlyHealthFailure uses the shorter WARP-only watchdog threshold.
func nextWarpOnlyHealthFailure(ready bool, healthErr error, failures int) (int, bool) {
	return nextWarpPathHealthFailure(ready, healthErr, failures, warpOnlyPathFailuresBeforeRestart)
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

// directPathFailureConfirmed distinguishes a failed persistent upstream session
// from a Direct route that cannot establish a fresh HTTP/2 connection. An empty
// server address is inconclusive and must not trigger a disruptive WARP switch.
func directPathFailureConfirmed(addr string) bool {
	return strings.TrimSpace(addr) != "" && !directMozillaReaches(addr)
}

// directMozillaReaches checks a fresh HTTP/2 session directly, outside both
// the VPN and WARP. A TLS handshake alone is insufficient: the failure being
// investigated is an unanswered HTTP/2 PING on the long-lived Mozilla session.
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
	if err := conn.HandshakeContext(ctx); err != nil || conn.ConnectionState().NegotiatedProtocol != "h2" {
		return false
	}
	transport := &http2.Transport{}
	clientConn, err := transport.NewClientConn(conn)
	if err != nil {
		return false
	}
	defer clientConn.Close()
	pingCtx, pingCancel := context.WithTimeout(ctx, directPathCheckLimit/2)
	defer pingCancel()
	return clientConn.Ping(pingCtx) == nil
}
