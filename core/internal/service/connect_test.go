package service

import (
	"context"
	"net/http"
	"testing"
	"time"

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

// A temporary upstream failure does not turn an explicit connect off.
func TestConnectRemainsPendingAfterTransientFailures(t *testing.T) {
	netstate.Report(true)
	d := newTestDaemon(t) // no supervisor, so no wake can complete
	d.Connect()
	time.Sleep(3 * connectPoll)
	if !d.IsOn() || !d.ConnectPending() {
		t.Fatalf("connect ended after transient failure: on=%t pending=%t failure=%q", d.IsOn(), d.ConnectPending(), connectFailure(t, d))
	}
	if got := connectFailure(t, d); got != "" {
		t.Fatalf("unexpected failure reason %q", got)
	}
}

// An offline phone keeps the explicit connect pending until the network returns.
func TestConnectWaitsIndefinitelyWhileOffline(t *testing.T) {
	netstate.Report(false)
	t.Cleanup(func() { netstate.Report(true) })
	d := newTestDaemon(t)
	d.Connect()
	time.Sleep(3 * connectPoll)
	if !d.IsOn() || !d.ConnectPending() {
		t.Fatalf("offline connect ended: on=%t pending=%t failure=%q", d.IsOn(), d.ConnectPending(), connectFailure(t, d))
	}
	netstate.Report(true)
	time.Sleep(3 * connectPoll)
	if !d.IsOn() || !d.ConnectPending() {
		t.Fatalf("connect ended after network returned without upstream: on=%t pending=%t failure=%q", d.IsOn(), d.ConnectPending(), connectFailure(t, d))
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
	waitForCondition(t, 5*time.Second, func() bool { return f.passes.Load() >= 3 })
	view, _ := d.StatusView()
	if got := f.passes.Load(); got < 3 || !view.ConnectPending || view.ConnectFailure != "" || !d.IsOn() {
		t.Fatalf("after transient retries: %d pass requests, pending=%t, failure=%q", got, view.ConnectPending, view.ConnectFailure)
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
