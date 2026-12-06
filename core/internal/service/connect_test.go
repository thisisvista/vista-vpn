package service

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/thisisvista/vista-vpn/core/internal/netcheck"
	"github.com/thisisvista/vista-vpn/core/internal/proxy"
)

func shortConnectWindow(t *testing.T) {
	t.Helper()
	old := connectWindow
	connectWindow = 100 * time.Millisecond
	t.Cleanup(func() { connectWindow = old })
}

func connectFailure(t *testing.T, d *Daemon) string {
	t.Helper()
	view, err := d.StatusView()
	if err != nil {
		t.Fatal(err)
	}
	return view.ConnectFailure
}

// A connect that never reaches Mozilla is given up: the proxy goes off,
// and the status says why.
func TestConnectGivesUpWhenNoAttemptCompletes(t *testing.T) {
	shortConnectWindow(t)
	d := newTestDaemon(t) // no supervisor, so no wake can complete
	d.Connect()
	waitForCondition(t, time.Second, func() bool { return !d.IsOn() })
	if got := connectFailure(t, d); got != proxy.FailureOther {
		t.Fatalf("reason %q, want %q", got, proxy.FailureOther)
	}
	// The next connect starts without the old reason.
	d.Connect()
	if got := connectFailure(t, d); got != "" {
		t.Fatalf("the old reason stays: %q", got)
	}
}

// One connection to Mozilla is enough; the proxy stays on after.
// Android keeps an explicit connect pending while offline, rather than
// turning the VPN off after the desktop connect window expires.
func TestAndroidConnectStaysOnPastConnectWindow(t *testing.T) {
	oldDeadline := connectHasDeadline
	connectHasDeadline = false
	t.Cleanup(func() { connectHasDeadline = oldDeadline })
	shortConnectWindow(t)

	d := newTestDaemon(t) // no supervisor and no successful wake
	d.Connect()
	time.Sleep(3 * connectWindow)
	view, err := d.StatusView()
	if err != nil {
		t.Fatal(err)
	}
	if !d.IsOn() || !view.ConnectPending || view.ConnectFailure != "" {
		t.Fatalf("Android connect must remain on and pending: on=%t pending=%t failure=%q",
			d.IsOn(), view.ConnectPending, view.ConnectFailure)
	}
	d.SetOn(false)
}

// Android must not give up after temporary network failures. When the
// physical network returns, NetworkChanged clears the old wake backoff.
func TestAndroidConnectStaysPendingOnTransientNetworkFailures(t *testing.T) {
	oldDeadline := connectHasDeadline
	connectHasDeadline = false
	t.Cleanup(func() { connectHasDeadline = oldDeadline })

	d := newTestDaemon(t)
	engine := &proxyEngine{}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	attempt := &connectAttempt{ctx: ctx, cancel: cancel}

	d.mu.Lock()
	d.engine = engine
	d.connectAttempt = attempt
	d.off = false
	d.mu.Unlock()

	for i := 0; i < connectWakeLimit+1; i++ {
		d.noteConnectFailure(engine, attempt, proxy.FailureNoNetwork, false)
		d.noteConnectFailure(engine, attempt, proxy.FailureUnreachable, false)
	}
	if !d.IsOn() || !d.ConnectPending() {
		t.Fatalf("transient network failures must keep VPN on and connect pending: on=%t pending=%t",
			d.IsOn(), d.ConnectPending())
	}

	// A failed wake has its own backoff. Returning to a usable physical
	// network must clear it so retryConnect can immediately try again.
	engine.idle.mu.Lock()
	engine.idle.wakeErr = context.DeadlineExceeded
	engine.idle.wakeRetryAt = time.Now().Add(time.Hour)
	engine.idle.wakeFailures = connectWakeLimit + 1
	engine.idle.mu.Unlock()
	d.networkChange(true)
	engine.idle.mu.Lock()
	cleared := engine.idle.wakeRetryAt.IsZero() && engine.idle.wakeFailures == 0
	engine.idle.mu.Unlock()
	if !cleared {
		t.Fatal("network return must clear the old wake backoff")
	}
	d.SetOn(false)
}

// A restored Android network must wake the engine even if the OS cannot
// provide a fingerprint for it.
func TestAndroidNetworkReturnWithoutFingerprintWakesEngine(t *testing.T) {
	d := newTestDaemon(t)
	engine := &proxyEngine{}

	d.mu.Lock()
	d.engine = engine
	d.off = false
	d.mu.Unlock()

	// Report the outage first, then simulate a restored network whose
	// fingerprint is still empty.
	d.NetworkChanged(false)
	engine.idle.mu.Lock()
	engine.idle.wakeErr = context.DeadlineExceeded
	engine.idle.wakeRetryAt = time.Now().Add(time.Hour)
	engine.idle.wakeFailures = connectWakeLimit + 1
	engine.idle.mu.Unlock()

	d.NetworkChangedWithIdentity(true, "")
	engine.idle.mu.Lock()
	cleared := engine.idle.wakeRetryAt.IsZero() && engine.idle.wakeFailures == 0
	engine.idle.mu.Unlock()
	if !cleared {
		t.Fatal("network return without a fingerprint must clear the old wake backoff")
	}
	d.SetOn(false)
}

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
	waitMessage(t, d, PhaseOff, "Proxy off")
	view, _ := d.StatusView()
	if got := f.passes.Load(); got != 2 || view.ConnectPending || view.ConnectFailure != proxy.FailureOther {
		t.Fatalf("after retries: %d pass requests, pending=%t, failure=%q", got, view.ConnectPending, view.ConnectFailure)
	}
}

// The app's button gives up; a browser's (a server's dashboard) does not.
func TestPowerFromABrowserIsNotGivenUp(t *testing.T) {
	shortConnectWindow(t)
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
