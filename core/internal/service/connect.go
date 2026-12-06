package service

import (
	"context"
	"time"

	"github.com/thisisvista/vista-vpn/core/internal/logx"
	"github.com/thisisvista/vista-vpn/core/internal/proxy"
)

// An explicit connect retries while the network is available. Time spent
// with no network does not consume the connect window.
var connectWindow = time.Minute

const (
	connectWakeLimit  = 2
	connectPoll       = 200 * time.Millisecond
	connectRetryDelay = 2 * time.Second
)

type connectAttempt struct {
	ctx      context.Context
	cancel   context.CancelFunc
	failures int // guarded by Daemon.mu
}

// Connect turns the proxy on for the user of an app. It keeps waiting while
// the phone has no network; the connect window starts when a network returns.
func (d *Daemon) Connect() {
	ctx, cancel := context.WithCancel(context.Background())
	attempt := &connectAttempt{ctx: ctx, cancel: cancel}
	d.mu.Lock()
	d.endConnectLocked()
	d.autoConnect = nil
	d.connectAttempt, d.connectFailure = attempt, ""
	d.lastTest = nil
	wasOff := d.off
	d.off = false
	d.mu.Unlock()
	if wasOff {
		logx.Info("proxy turned on=true")
		d.RequestRestart()
	}
	go d.retryConnect(attempt)
	go d.watchConnect(attempt)
}

// markConnected completes an explicit connect only for the current engine.
func (d *Daemon) markConnected(engine *proxyEngine, attempt *connectAttempt) {
	d.mu.Lock()
	if d.connectAttempt == attempt && d.engine == engine && !d.off {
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


// wakeConnect notifies an explicit connect without making it poll while
// waiting for the network or for the supervisor to create the engine.
func (d *Daemon) wakeConnect() {
	select {
	case d.connectWake <- struct{}{}:
	default:
	}
	select {
	case d.connectStateWake <- struct{}{}:
	default:
	}
}

// retryConnect drives the same wake path as client traffic. While offline
// or before the engine exists it sleeps on events instead of polling; online
// wake failures retain the short retry interval.
func (d *Daemon) retryConnect(attempt *connectAttempt) {
	for attempt.ctx.Err() == nil {
		engine := d.currentEngine()
		if engine != nil {
			if _, release, err := d.useController(engine, wakeForClient); err == nil {
				release()
				d.markConnected(engine, attempt)
				return
			}
		}
		if engine == nil || d.mustWaitForNetwork() {
			select {
			case <-d.stop:
				return
			case <-attempt.ctx.Done():
				return
			case <-d.connectWake:
			}
			continue
		}
		timer := time.NewTimer(connectPoll)
		select {
		case <-d.stop:
			timer.Stop()
			return
		case <-attempt.ctx.Done():
			timer.Stop()
			return
		case <-d.connectWake:
			timer.Stop()
		case <-timer.C:
		}
	}
}

func (d *Daemon) watchConnect(attempt *connectAttempt) {
	var timer *time.Timer
	var timeout <-chan time.Time
	startWindow := func() {
		timer = time.NewTimer(connectWindow)
		timeout = timer.C
	}
	stopWindow := func() {
		if timer == nil {
			return
		}
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer = nil
		timeout = nil
	}

	if !d.mustWaitForNetwork() {
		startWindow()
	}
	defer stopWindow()
	for {
		select {
		case <-d.stop:
			attempt.cancel()
			return
		case <-attempt.ctx.Done():
			return
		case <-d.connectStateWake:
			// Network callbacks pause the deadline offline and restart it
			// only when a usable underlying network returns.
			if d.mustWaitForNetwork() {
				stopWindow()
			} else if timer == nil {
				startWindow()
			}
		case <-timeout:
			timer = nil
			timeout = nil
			if d.mustWaitForNetwork() {
				continue
			}
			// A still-running call has no confirmed cause. Use a neutral final
			// message unless the supervisor knows what prevented it to start.
			d.mu.Lock()
			reason := proxy.FailureOther
			switch d.state.Code {
			case CodeWaitingForNetwork:
				reason = proxy.FailureNoNetwork
			case CodeNoAccounts, CodeNoUsableAccount:
				reason = proxy.FailureNoAccount
			}
			d.mu.Unlock()
			d.failConnect(attempt, reason)
			return
		}
	}
}

// noteConnectFailure counts actual wakes, not requests rejected during
// backoff. A quota or account error that cannot improve soon ends the wait.
func (d *Daemon) noteConnectFailure(engine *proxyEngine, attempt *connectAttempt, code string, lasting bool) {
	if attempt == nil || d.mustWaitForNetwork() {
		return
	}
	d.mu.Lock()
	if d.connectAttempt != attempt || d.engine != engine || d.off || attempt.ctx.Err() != nil {
		d.mu.Unlock()
		return
	}
	attempt.failures++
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
