package service

import (
	"testing"
	"time"
)

func TestUnreadyWarpRouteOverridesFreshHealthCache(t *testing.T) {
	cases := []struct {
		name string
		present, running, ready, fresh bool
		want bool
	}{
		{name: "ready and fresh", present: true, running: true, ready: true, fresh: true, want: false},
		{name: "lost tunnel despite fresh result", present: true, running: true, ready: false, fresh: true, want: true},
		{name: "stopped process despite fresh result", present: true, running: false, ready: false, fresh: true, want: true},
		{name: "missing manager despite fresh result", present: false, running: false, ready: false, fresh: true, want: true},
		{name: "ready but stale result", present: true, running: true, ready: true, fresh: false, want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := warpPathCheckRequired(tc.present, tc.running, tc.ready, tc.fresh); got != tc.want {
				t.Fatalf("check required = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestUnreadyWarpRouteTriggersRecovery(t *testing.T) {
	cases := []struct {
		name string
		present, running, ready bool
		want bool
	}{
		{name: "missing manager", present: false, running: false, ready: false, want: true},
		{name: "stopped manager", present: true, running: false, ready: false, want: true},
		{name: "reconnecting tunnel", present: true, running: true, ready: false, want: true},
		{name: "healthy tunnel", present: true, running: true, ready: true, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := warpTunnelNeedsRecovery(tc.present, tc.running, tc.ready); got != tc.want {
				t.Fatalf("needs recovery = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestWarpRestartMustSucceedBeforeRebuildingRunningManager(t *testing.T) {
	cases := []struct {
		name string
		present, running, restarted bool
		want bool
	}{
		{name: "missing manager can be rebuilt", present: false, running: false, restarted: false, want: true},
		{name: "stopped manager can be started again", present: true, running: false, restarted: false, want: true},
		{name: "running manager restarted", present: true, running: true, restarted: true, want: true},
		{name: "running manager failed to stop", present: true, running: true, restarted: false, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := warpRestartAllowsRebuild(tc.present, tc.running, tc.restarted); got != tc.want {
				t.Fatalf("rebuild allowed = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestPathWatchResetForNetworkChange(t *testing.T) {
	now := time.Now()
	w := pathWatch{
		fails: []time.Time{now},
		checking: true,
		warpOK: now,
		changed: now,
	}
	w.resetForNetworkChange()
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.fails) != 0 || !w.warpOK.IsZero() || !w.changed.IsZero() {
		t.Fatalf("network change must clear prior route health: fails=%v warpOK=%v changed=%v", w.fails, w.warpOK, w.changed)
	}
	if !w.checking {
		t.Fatal("network change must leave the in-flight probe guard set until that probe exits")
	}
}

func TestCloudflareTraceConfirmsWarp(t *testing.T) {
	for _, body := range []string{
		"fl=abc\nwarp=on\n",
		"fl=abc\nwarp=plus\n",
	} {
		if !cloudflareTraceConfirmsWarp(body) {
			t.Fatalf("expected WARP trace to be accepted: %q", body)
		}
	}
	for _, body := range []string{
		"fl=abc\nwarp=off\n",
		"fl=abc\n",
		"warp=onward\n",
	} {
		if cloudflareTraceConfirmsWarp(body) {
			t.Fatalf("unexpected WARP trace acceptance: %q", body)
		}
	}
}

func TestPathWatchDirectFailuresRequireThreeWithinTwoMinutes(t *testing.T) {
	var w pathWatch
	base := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	if w.noteDirectFailure(base) { t.Fatal("first failure must not trigger path recovery") }
	if w.noteDirectFailure(base.Add(30 * time.Second)) { t.Fatal("second failure must not trigger path recovery") }
	if !w.noteDirectFailure(base.Add(time.Minute)) { t.Fatal("third failure within two minutes must trigger path recovery") }
}

func TestPathWatchDirectFailuresExpireOutsideWindow(t *testing.T) {
	var w pathWatch
	base := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	if w.noteDirectFailure(base) { t.Fatal("first failure triggered recovery") }
	if w.noteDirectFailure(base.Add(3 * time.Minute)) { t.Fatal("expired failure must not count") }
	if w.noteDirectFailure(base.Add(3*time.Minute + time.Second)) { t.Fatal("second recent failure must not trigger recovery") }
}

func TestDirectRecoveryMakesNextFallbackPrewarmImmediateOnce(t *testing.T) {
	d := &Daemon{}
	e := &proxyEngine{warpOperatorKey: "AS123", warpOperatorCountry: "IR"}
	d.noteDirectWarpRecovery(e)

	if got := d.warpFallbackHeadStartFor(e); got != 0 {
		t.Fatalf("first fallback after Direct recovery head start = %s, want 0", got)
	}
	if got := d.warpFallbackHeadStartFor(e); got != 2*time.Second {
		t.Fatalf("subsequent Iranian fallback head start = %s, want 2s", got)
	}
}

func TestDirectRecoveryHintDoesNotCrossOperators(t *testing.T) {
	d := &Daemon{}
	first := "AS123"
	d.warpDirectRecovered.Store(&first)
	e := &proxyEngine{warpOperatorKey: "AS456", warpOperatorCountry: "NL"}
	if got := d.warpFallbackHeadStartFor(e); got != 5*time.Second {
		t.Fatalf("different operator head start = %s, want 5s", got)
	}
}

func TestDirectPathFailureRequiresFreshHTTP2ProbeFailure(t *testing.T) {
	original := directMozillaReaches
	defer func() { directMozillaReaches = original }()

	directMozillaReaches = func(string) bool { return true }
	if directPathFailureConfirmed("mozilla.example:443") {
		t.Fatal("a successful fresh HTTP/2 probe must not be classified as a Direct-path failure")
	}

	directMozillaReaches = func(string) bool { return false }
	if !directPathFailureConfirmed("mozilla.example:443") {
		t.Fatal("a failed fresh HTTP/2 probe must confirm the Direct path is unavailable")
	}
	if directPathFailureConfirmed("") {
		t.Fatal("an empty server address is inconclusive")
	}
}
