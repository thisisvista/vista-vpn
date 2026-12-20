package service

import (
	"errors"
	"testing"
	"time"
)

func TestUnreadyWarpRouteDoesNotBlameMozillaServer(t *testing.T) {
	cases := []struct {
		name string
		present, running, ready bool
		want bool
	}{
		{name: "missing manager", present: false, running: false, ready: false, want: false},
		{name: "stopped manager", present: true, running: false, ready: false, want: false},
		{name: "reconnecting tunnel", present: true, running: true, ready: false, want: false},
		{name: "healthy tunnel", present: true, running: true, ready: true, want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := warpTunnelReadyForServerBlame(tc.present, tc.running, tc.ready); got != tc.want {
				t.Fatalf("ready for server blame = %v, want %v", got, tc.want)
			}
		})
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

func TestWarpOnlyWatchDetectsLostTunnelAndUsesConsecutiveFailures(t *testing.T) {
	if warpOnlyPathCheckEvery >= warpPathCheckEvery {
		t.Fatalf("WARP-only check interval %s should be shorter than shared interval %s", warpOnlyPathCheckEvery, warpPathCheckEvery)
	}
	if warpOnlyPathCheckLimit >= warpPathCheckLimit {
		t.Fatalf("WARP-only timeout %s should be bounded below shared timeout %s", warpOnlyPathCheckLimit, warpPathCheckLimit)
	}

	// Aether may remain alive while its MASQUE tunnel is not ready. That
	// state must count as a failed health check even without an HTTP probe.
	failures, restart := nextWarpOnlyHealthFailure(false, nil, 0)
	if failures != 1 || restart {
		t.Fatalf("first lost-tunnel check = (%d, %v), want (1, false)", failures, restart)
	}
	failures, restart = nextWarpOnlyHealthFailure(false, nil, failures)
	if failures != 2 || !restart {
		t.Fatalf("second lost-tunnel check = (%d, %v), want (2, true)", failures, restart)
	}

	// A successful probe clears the consecutive-failure streak.
	failures, restart = nextWarpOnlyHealthFailure(true, nil, 1)
	if failures != 0 || restart {
		t.Fatalf("healthy tunnel result = (%d, %v), want (0, false)", failures, restart)
	}
	failures, restart = nextWarpOnlyHealthFailure(true, errors.New("probe failed"), 0)
	if failures != 1 || restart {
		t.Fatalf("first failed probe = (%d, %v), want (1, false)", failures, restart)
	}
}


func TestAutomaticWarpWatchCountsLostTunnelAsUnhealthy(t *testing.T) {
	failures, restart := nextWarpPathHealthFailure(false, nil, 0, warpPathFailuresBeforeRestart)
	if failures != 1 || restart {
		t.Fatalf("first lost-tunnel check = (%d, %v), want (1, false)", failures, restart)
	}
	failures, restart = nextWarpPathHealthFailure(false, nil, failures, warpPathFailuresBeforeRestart)
	if failures != 2 || restart {
		t.Fatalf("second lost-tunnel check = (%d, %v), want (2, false)", failures, restart)
	}
	failures, restart = nextWarpPathHealthFailure(false, nil, failures, warpPathFailuresBeforeRestart)
	if failures != 3 || !restart {
		t.Fatalf("third lost-tunnel check = (%d, %v), want (3, true)", failures, restart)
	}

	failures, restart = nextWarpPathHealthFailure(true, nil, failures, warpPathFailuresBeforeRestart)
	if failures != 0 || restart {
		t.Fatalf("healthy tunnel result = (%d, %v), want (0, false)", failures, restart)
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
