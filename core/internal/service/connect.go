package service

import (
	"context"
	"time"

	"github.com/thisisvista/vista-vpn/core/internal/config"
	"github.com/thisisvista/vista-vpn/core/internal/logx"
	"github.com/thisisvista/vista-vpn/core/internal/netstate"
	"github.com/thisisvista/vista-vpn/core/internal/proxy"
)

// Match Arman's bounded explicit-connect windows: a normal route gets one
// minute, Automatic WARP fallback gets three, and WARP-only/Always gets ten.
// A WARP startup or gateway search must not consume the shorter Direct window.
var (
	connectWindow         = time.Minute
	connectWindowWarp     = 3 * time.Minute
	connectWindowWarpOnly = 10 * time.Minute
)

const (
	connectWakeLimit  = 2
	connectPoll       = 200 * time.Millisecond
	connectRetryDelay = 2 * time.Second
)

// explicitConnectWindow mirrors Arman's warpWanted policy: the longer
// window applies only when WARP is actually available and can be used
// (not when an upstream proxy is active).
func explicitConnectWindow(cfg config.Config, aetherAvailable, warpChosen bool) time.Duration {
	if !aetherAvailable {
		return connectWindow
	}
	// Arman's WARP-only selection (including the temporary Servers-page
	// choice) is independent of the upstream proxy; fallback/Always are not.
	if cfg.Warp.Mode == config.WarpModeOnly || warpChosen {
		return connectWindowWarpOnly
	}
	if cfg.Network.UpstreamProxyInUse() != "" {
		return connectWindow
	}
	switch cfg.Warp.Mode {
	case config.WarpModeAlways:
		return connectWindowWarpOnly
	case config.WarpModeFallback:
		return connectWindowWarp
	default:
		return connectWindow
	}
}

type connectAttempt struct {
	ctx      context.Context
	cancel   context.CancelFunc
	// stale is the engine Restart replaces; it cannot complete this attempt.
	stale    *proxyEngine
	failures int // guarded by Daemon.mu
}

// Connect turns the proxy on and retries within the mode's bounded window,
// unless it succeeds or the user cancels it.
func (d *Daemon) Connect() { d.connect(nil) }

// Restart drops the current engine and starts a fresh connection attempt.
// The stale engine cannot satisfy the new attempt while the supervisor is
// replacing it. This mirrors Arman's notification Restart behavior.
func (d *Daemon) Restart() {
	logx.Info("the connection restarts from a fresh engine, as requested")
	d.endAutoConnect()
	// If the proxy is already off, its supervisor may be holding a ready
	// WARP sidecar for the idle grace period. A manual Restart must discard
	// that sidecar too, just as Arman does.
	stale := d.currentEngine()
	// Discard the active engine, or the reusable idle/prewarming sidecar when
	// there is no published engine yet. This also covers Restart during startup.
	if stale != nil {
		d.restartDropWarp.Store(true)
	} else {
		d.restartDropIdleWarp.Store(true)
	}
	proxy.ForgetEdgeFailures()
	d.connect(stale)
}

// connect starts an explicit attempt. When stale is non-nil, it is the engine
// that Restart is replacing and must not complete the new connection.
func (d *Daemon) connect(stale *proxyEngine) {
	d.cancelOffWarpPing()
	ctx, cancel := context.WithTimeout(context.Background(), explicitConnectWindow(d.config(), d.aetherBinaryPath != "", d.warpChosen.Load()))
	attempt := &connectAttempt{ctx: ctx, cancel: cancel, stale: stale}
	d.mu.Lock()
	d.endConnectLocked()
	d.autoConnect = nil
	d.connectAttempt, d.connectFailure = attempt, ""
	d.lastTest = nil
	wasOff := d.off
	d.off = false
	d.mu.Unlock()
	if wasOff || stale != nil || d.restartDropWarp.Load() || d.restartDropIdleWarp.Load() {
		if wasOff {
			logx.Info("proxy turned on=true")
		}
		d.RequestRestart()
	}
	go d.retryConnect(attempt)
	go d.watchConnect(attempt)
}

// markConnected completes an explicit connect only for the current engine.
func (d *Daemon) markConnected(engine *proxyEngine, attempt *connectAttempt) {
	if attempt == nil {
		return
	}
	d.mu.Lock()
	if attempt != nil && d.connectAttempt == attempt && d.engine == engine && engine != attempt.stale && !d.off {
		d.endConnectLocked()
	}
	d.mu.Unlock()
}

// ConnectPending reports that the explicit connection can still retry.
func (d *Daemon) ConnectPending() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.connectAttempt != nil
}

// endConnect ends a connect attempt: the user acted.
func (d *Daemon) endConnect() {
	d.mu.Lock()
	d.endConnectLocked()
	d.mu.Unlock()
}

func (d *Daemon) endConnectLocked() {
	if d.connectAttempt != nil {
		d.connectAttempt.cancel()
		d.connectAttempt = nil
	}
}

// retryConnect drives the same wake path as client traffic. It respects
// wakeRetryAt and shares the wake lock with any incoming client or test.
func (d *Daemon) retryConnect(attempt *connectAttempt) {
	ticker := time.NewTicker(connectPoll)
	defer ticker.Stop()
	for attempt.ctx.Err() == nil {
		if engine := d.currentEngine(); engine != nil && engine != attempt.stale {
			if _, release, err := d.useController(engine, wakeForClient); err == nil {
				release()
				d.markConnected(engine, attempt)
				return
			}
		}
		select {
		case <-d.stop:
			return
		case <-attempt.ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// watchConnect gives up only when the explicit-connect window expires. A
// network outage is reported distinctly; temporary upstream errors remain
// retryable until the mode-specific deadline.
func (d *Daemon) watchConnect(attempt *connectAttempt) {
	select {
	case <-d.stop:
		attempt.cancel()
		return
	case <-attempt.ctx.Done():
	}
	if attempt.ctx.Err() != context.DeadlineExceeded {
		return
	}
	d.mu.Lock()
	reason := proxy.FailureOther
	switch d.state.Code {
	case CodeWaitingForNetwork:
		reason = proxy.FailureNoNetwork
	case CodeNoAccounts, CodeNoUsableAccount:
		reason = proxy.FailureNoAccount
	}
	d.mu.Unlock()
	if netstate.ReportedDown() {
		reason = proxy.FailureNoNetwork
	}
	d.failConnect(attempt, reason)
}

// noteConnectFailure counts actual failed wakes. WARP startup or tunnel-loss
// failures do not consume the limited Direct/Guardian retries.
func (d *Daemon) noteConnectFailure(engine *proxyEngine, attempt *connectAttempt, code string, lasting bool) {
	if attempt == nil {
		return
	}
	d.mu.Lock()
	if d.connectAttempt != attempt || d.engine != engine || (attempt.stale != nil && engine == attempt.stale) || d.off || attempt.ctx.Err() != nil {
		d.mu.Unlock()
		return
	}
	if code != failureWarp {
		attempt.failures++
	}
	done := lasting || attempt.failures >= connectWakeLimit
	d.mu.Unlock()
	if done {
		d.failConnect(attempt, code)
	}
}

func (d *Daemon) failConnect(attempt *connectAttempt, reason string) {
	d.mu.Lock()
	if d.connectAttempt != attempt || d.off {
		d.mu.Unlock()
		return
	}
	d.endConnectLocked()
	d.connectFailure, d.off = reason, true
	d.mu.Unlock()
	logx.Warn("connection attempts ended; the proxy is off again reason=%s", reason)
	d.RequestRestart()
}

// RetryNow drops the waits that failures left before the next attempt, for
// a user who is looking (the app came to the front): the next connection
// tries at once. Failures that retrying cannot fix (a spent quota, an
// account that must sign in again) keep theirs.
func (d *Daemon) RetryNow() {
	engine := d.currentEngine()
	if engine == nil {
		return
	}
	engine.retryNow()
	if controller := engine.currentController(); controller != nil {
		controller.RetryNow()
	}
}
