package service

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/thisisvista/vista-vpn/core/internal/config"
	"github.com/thisisvista/vista-vpn/core/internal/netcheck"
	"github.com/thisisvista/vista-vpn/core/internal/netstate"
	"github.com/thisisvista/vista-vpn/core/internal/proxy"
)

func connectFailure(t *testing.T, d *Daemon) string {
	t.Helper()
	view, err := d.StatusView()
	if err != nil {
		t.Fatal(err)
	}
	return view.ConnectFailure
}

func shortConnectWindows(t *testing.T) {
	t.Helper()
	oldNormal, oldFallback, oldWarpOnly := connectWindow, connectWindowWarp, connectWindowWarpOnly
	connectWindow, connectWindowWarp, connectWindowWarpOnly = 150*time.Millisecond, 150*time.Millisecond, 150*time.Millisecond
	t.Cleanup(func() {
		connectWindow, connectWindowWarp, connectWindowWarpOnly = oldNormal, oldFallback, oldWarpOnly
	})
}

// The explicit-connect deadline follows Arman's warpWanted policy.
func TestExplicitConnectWindowMatchesArman(t *testing.T) {
	for _, test := range []struct {
		name string
		cfg config.Config
		aether bool
		warpChosen bool
		want time.Duration
	}{
		{name: "WARP off", cfg: config.Config{Warp: config.Warp{Mode: config.WarpModeOff}}, aether: true, want: time.Minute},
		{name: "Automatic", cfg: config.Config{Warp: config.Warp{Mode: config.WarpModeFallback}}, aether: true, want: 3 * time.Minute},
		{name: "Always", cfg: config.Config{Warp: config.Warp{Mode: config.WarpModeAlways}}, aether: true, want: 10 * time.Minute},
		{name: "WARP only", cfg: config.Config{Warp: config.Warp{Mode: config.WarpModeOnly}}, aether: true, want: 10 * time.Minute},
		{name: "WARP only with active upstream proxy", cfg: config.Config{Warp: config.Warp{Mode: config.WarpModeOnly}, Network: config.Network{UpstreamProxyEnabled: true, UpstreamProxy: "127.0.0.1:1080"}}, aether: true, want: 10 * time.Minute},
		{name: "temporary WARP choice with active upstream proxy", cfg: config.Config{Network: config.Network{UpstreamProxyEnabled: true, UpstreamProxy: "127.0.0.1:1080"}}, aether: true, warpChosen: true, want: 10 * time.Minute},
		{name: "Automatic without Aether", cfg: config.Config{Warp: config.Warp{Mode: config.WarpModeFallback}}, want: time.Minute},
		{name: "Automatic with active upstream proxy", cfg: config.Config{Warp: config.Warp{Mode: config.WarpModeFallback}, Network: config.Network{UpstreamProxyEnabled: true, UpstreamProxy: "127.0.0.1:1080"}}, aether: true, want: time.Minute},
		{name: "Always with active upstream proxy", cfg: config.Config{Warp: config.Warp{Mode: config.WarpModeAlways}, Network: config.Network{UpstreamProxyEnabled: true, UpstreamProxy: "127.0.0.1:1080"}}, aether: true, want: time.Minute},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := explicitConnectWindow(test.cfg, test.aether, test.warpChosen); got != test.want {
				t.Errorf("window=%s, want %s", got, test.want)
			}
		})
	}
}

// Restart must wait for a fresh engine: the old engine cannot complete
// the attempt or consume its retry budget while the supervisor replaces it.
func TestRestartWaitsForFreshEngine(t *testing.T) {
	d := newTestDaemon(t)
	d.warpChosen.Store(true)
	stale := &proxyEngine{}
	d.mu.Lock()
	d.engine = stale
	d.off = false
	d.mu.Unlock()

	d.Restart()
	t.Cleanup(d.endConnect)

	d.mu.Lock()
	attempt := d.connectAttempt
	d.mu.Unlock()
	if attempt == nil || attempt.stale != stale {
		t.Fatal("Restart did not retain the engine it is replacing")
	}
	if !d.warpChosen.Load() {
		t.Fatal("Restart must preserve the user's temporary WARP choice")
	}
	select {
	case <-d.restart:
	default:
		t.Fatal("Restart did not wake the engine supervisor")
	}

	d.markConnected(stale, attempt)
	d.noteConnectFailure(stale, attempt, proxy.FailureOther, false)
	d.mu.Lock()
	pending, failures := d.connectAttempt == attempt, attempt.failures
	d.mu.Unlock()
	if !pending || failures != 0 {
		t.Fatalf("stale engine affected restarted attempt: pending=%t failures=%d", pending, failures)
	}
}

// A connect that never reaches Mozilla is given up within the selected window.
func TestConnectGivesUpWhenNoAttemptCompletes(t *testing.T) {
	netstate.Report(true)
	shortConnectWindows(t)
	d := newTestDaemon(t) // no supervisor, so no wake can complete
	d.Connect()
	waitForCondition(t, time.Second, func() bool { return !d.IsOn() })
	if got := connectFailure(t, d); got != proxy.FailureOther {
		t.Fatalf("reason %q, want %q", got, proxy.FailureOther)
	}
	d.Connect()
	if got := connectFailure(t, d); got != "" {
		t.Fatalf("the old failure remains after a new connect: %q", got)
	}
	d.endConnect()
}

// An offline phone also gets a bounded attempt, with a specific no-network reason.
func TestConnectGivesUpWhenOffline(t *testing.T) {
	netstate.Report(false)
	t.Cleanup(func() { netstate.Report(true) })
	shortConnectWindows(t)
	d := newTestDaemon(t)
	d.Connect()
	waitForCondition(t, time.Second, func() bool { return !d.IsOn() })
	if got := connectFailure(t, d); got != proxy.FailureNoNetwork {
		t.Fatalf("reason %q, want %q", got, proxy.FailureNoNetwork)
	}
}

// WARP gateway searches and lost-tunnel recoveries do not consume the
// limited Guardian/Direct wake retries; two other failed wakes end Connect.
func TestConnectKeepsGoingWhileWarpSearches(t *testing.T) {
	netstate.Report(true)
	d := newTestDaemon(t)
	d.Connect()
	d.mu.Lock()
	attempt, engine := d.connectAttempt, d.engine
	d.mu.Unlock()
	for range 3 {
		d.noteConnectFailure(engine, attempt, failureWarp, false)
	}
	if !d.IsOn() {
		t.Fatal("WARP failures ended the explicit connect")
	}
	for range connectWakeLimit {
		d.noteConnectFailure(engine, attempt, proxy.FailureOther, false)
	}
	if d.IsOn() || d.ConnectPending() {
		t.Fatalf("non-WARP failures did not end connect: on=%t pending=%t", d.IsOn(), d.ConnectPending())
	}
}

// One connection to Mozilla is enough; the proxy stays on after.
func TestConnectThatReachedMozillaStaysOn(t *testing.T) {
	d, f := runLazyDaemon(t)
	d.SetOn(false)
	waitMessage(t, d, PhaseOff, "Proxy off")
	d.Connect()
	waitForCondition(t, 5*time.Second, func() bool {
		view, _ := d.StatusView()
		return view.Pass != nil && !view.ConnectPending
	})
	if !d.IsOn() || connectFailure(t, d) != "" {
		t.Fatalf("on %t, reason %q", d.IsOn(), connectFailure(t, d))
	}
	if got := f.passes.Load(); got != 1 {
		t.Fatalf("the button must wake the proxy without client traffic: got %d pass requests", got)
	}
}

func TestConnectRetriesBeforePublishingFailure(t *testing.T) {
	oldCheck := netcheck.Check
	netcheck.Check = func(context.Context) netcheck.Result { return netcheck.Online }
	t.Cleanup(func() { netcheck.Check = oldCheck })

	d, f := runLazyDaemon(t)
	d.SetOn(false)
	waitMessage(t, d, PhaseOff, "Proxy off")
	f.guardianFails.Store(true)
	d.Connect()
	waitForCondition(t, 5*time.Second, func() bool {
		view, _ := d.StatusView()
		return view.Proxy != nil && view.Proxy.WakeError != ""
	})
	if view, _ := d.StatusView(); !view.ConnectPending || view.ConnectFailure != "" || !d.IsOn() {
		t.Fatalf("the first failure must leave the connect pending: pending=%t failure=%q", view.ConnectPending, view.ConnectFailure)
	}
	waitForCondition(t, 8*time.Second, func() bool { return !d.IsOn() })
	view, _ := d.StatusView()
	if got := f.passes.Load(); got != connectWakeLimit || view.ConnectPending || view.ConnectFailure != proxy.FailureOther {
		t.Fatalf("after bounded retries: %d pass requests, pending=%t, failure=%q", got, view.ConnectPending, view.ConnectFailure)
	}
}

// The app's button gives up; a browser's (a server's dashboard) does not.
func TestPowerFromABrowserIsNotGivenUp(t *testing.T) {
	d := runOffDaemon(t, "clear")
	if rec := newDashboardClient(t, d).do(http.MethodPost, "/api/power", map[string]bool{"on": true}); rec.Code != http.StatusOK {
		t.Fatalf("on: %d", rec.Code)
	}
	waitMessage(t, d, PhaseRunning, "Proxy running")
	time.Sleep(300 * time.Millisecond)
	if !d.IsOn() {
		t.Fatal("a browser's connect was given up")
	}
}

// A daemon set off before it runs (the desktop and phone apps start it so)
// says so from the first status: the app shows a starting state as
// connecting, and routing loads before the run reaches the engine.
func TestADaemonSetOffSaysOffBeforeItRuns(t *testing.T) {
	d := newTestDaemon(t)
	d.Off()
	if d.state.Phase != PhaseOff || d.state.Message != "Proxy off" {
		t.Fatalf("state %q %q before the run", d.state.Phase, d.state.Message)
	}
}


func TestManualRestartDoesNotPreserveActiveWarp(t *testing.T) {
	engine := &proxyEngine{cfg: config.Config{
		Network: config.Network{},
		Warp: config.Warp{Mode: config.WarpModeAlways},
	}}
	current := engine.cfg
	if shouldPreserveWarpAfterStop(false, true, current, engine) {
		t.Fatal("manual Restart must discard the active WARP sidecar")
	}
	if !shouldPreserveWarpAfterStop(false, false, current, engine) {
		t.Fatal("ordinary reconnect should preserve a matching WARP sidecar")
	}
	if shouldPreserveWarpAfterStop(true, false, current, engine) {
		t.Fatal("shutdown must not preserve the WARP sidecar")
	}
}


func TestRestartDuringStartupForcesFreshEngine(t *testing.T) {
	d := newTestDaemon(t)
	d.mu.Lock()
	d.off = false
	d.engine = nil
	d.mu.Unlock()

	d.Restart()
	t.Cleanup(d.endConnect)
	if !d.restartDropIdleWarp.Load() {
		t.Fatal("Restart during startup must discard any idle or prewarming WARP sidecar")
	}
	select {
	case <-d.restart:
	default:
		t.Fatal("Restart during startup did not wake the supervisor")
	}
}
