package service

import (
	"context"
	"errors"
	"testing"

	"github.com/thisisvista/vista-vpn/core/internal/config"
	"github.com/thisisvista/vista-vpn/core/internal/proxy"
	"github.com/thisisvista/vista-vpn/core/internal/warp"
)

func TestWarpOnlyNeedsReset(t *testing.T) {
	for _, tt := range []struct {
		name        string
		running     bool
		tunnelReady bool
		want        bool
	}{
		{name: "stopped engine", running: false, tunnelReady: false, want: false},
		{name: "ready engine", running: true, tunnelReady: true, want: false},
		{name: "running without tunnel", running: true, tunnelReady: false, want: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := warpOnlyNeedsReset(tt.running, tt.tunnelReady); got != tt.want {
				t.Fatalf("warpOnlyNeedsReset(%t, %t) = %t, want %t", tt.running, tt.tunnelReady, got, tt.want)
			}
		})
	}
}

func TestShouldRetestWarpAfterReady(t *testing.T) {
	for _, tt := range []struct {
		name                string
		warpOnly            bool
		usingScopedUpstream bool
		hasLastTest         bool
		lastTestOK          bool
		want                bool
	}{
		{name: "WARP Only always retests", warpOnly: true, want: true},
		{name: "active WARP route retests a failed test", usingScopedUpstream: true, hasLastTest: true, want: true},
		{name: "active WARP route does not retest a passed test", usingScopedUpstream: true, hasLastTest: true, lastTestOK: true, want: false},
		{name: "background prewarm does not retest", hasLastTest: true, want: false},
		{name: "no previous test does not retest fallback", usingScopedUpstream: true, want: false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := shouldRetestWarpAfterReady(tt.warpOnly, tt.usingScopedUpstream, tt.hasLastTest, tt.lastTestOK); got != tt.want {
				t.Fatalf("shouldRetestWarpAfterReady() = %t, want %t", got, tt.want)
			}
		})
	}
}

func TestWaitForWarpManagerReadyHonorsCancellation(t *testing.T) {
	manager := warp.New("/unused", t.TempDir())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := waitForWarpManagerReady(ctx, manager); !errors.Is(err, context.Canceled) {
		t.Fatalf("wait error = %v, want context.Canceled", err)
	}
}

func TestNormalizeWarpPrewarmStartError(t *testing.T) {
	// Running may already be false while Manager.Wait is still clearing the
	// previous child and the lifetime supervisor is about to restart it.
	if err := normalizeWarpPrewarmStartError(warp.ErrAlreadyRunning); err != nil {
		t.Fatalf("in-flight supervisor transition should be readiness-checked: %v", err)
	}
	want := errors.New("startup failed")
	if err := normalizeWarpPrewarmStartError(want); !errors.Is(err, want) {
		t.Fatalf("ordinary startup failure must be preserved, got %v", err)
	}
}

func TestDisconnectCancelsWarpStartupImmediately(t *testing.T) {
	startupCtx, cancel := context.WithCancel(context.Background())
	defer cancel()

	engine := &proxyEngine{warpStartCancel: cancel}
	d := &Daemon{engine: engine}
	d.SetOn(false)

	select {
	case <-startupCtx.Done():
		// Disconnect must cancel the detached WARP prewarm immediately.
	default:
		t.Fatal("Disconnect did not cancel the in-flight WARP startup")
	}
}

func TestDisconnectCancelsWARPOnlyStartupBeforeEnginePublication(t *testing.T) {
	d := &Daemon{}
	engine := &proxyEngine{}
	startupCtx, finish := d.beginWarpStartup(engine, context.Background())
	defer finish()

	// superviseEngine does not publish d.engine until startEngine returns.
	// Disconnect must still find and cancel this in-flight startup.
	d.SetOn(false)
	select {
	case <-startupCtx.Done():
	default:
		t.Fatal("Disconnect did not cancel WARP startup before engine publication")
	}
}

func TestWarpStatusState(t *testing.T) {
	tests := []struct {
		name     string
		ready    bool
		starting bool
		active   bool
		err      error
		want     string
	}{
		{name: "idle", want: "idle"},
		{name: "starting", starting: true, want: "starting"},
		{name: "ready", ready: true, want: "ready"},
		{name: "error", err: errors.New("private engine error"), want: "error"},
		{name: "active takes precedence", ready: true, active: true, err: errors.New("stale error"), want: "active"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := warpStatusState(tt.ready, tt.starting, tt.active, tt.err); got != tt.want {
				t.Fatalf("warpStatusState() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestWarpStatusOmitsOffModeAndReportsIdleBeforeEngineStarts(t *testing.T) {
	d := &Daemon{}
	if got := d.warpStatus(config.WarpModeOff, nil); got != nil {
		t.Fatalf("Off mode returned WARP status %+v", got)
	}
	got := d.warpStatus(config.WarpModeAlways, nil)
	if got == nil || got.Mode != config.WarpModeAlways || got.State != "idle" || got.Ready || got.Active {
		t.Fatalf("WARP status before engine start = %+v", got)
	}
}


func TestTemporaryWARPChoiceOverridesOffModeInStatus(t *testing.T) {
	d := &Daemon{}
	d.warpChosen.Store(true)
	status := d.warpStatus(config.WarpModeOff, nil)
	if status == nil || status.Mode != config.WarpModeOnly {
		t.Fatalf("temporary WARP choice status = %+v", status)
	}
}

func TestTemporaryWARPChoiceRequiresPackagedEngine(t *testing.T) {
	d := &Daemon{}
	if err := d.SetLocation(WarpLocation); err == nil {
		t.Fatal("expected WARP selection to fail without the packaged engine")
	}
	if d.warpChosen.Load() {
		t.Fatal("WARP choice must remain off when the engine is unavailable")
	}
}

func TestTemporaryWARPChoiceDoesNotChangeSavedLocation(t *testing.T) {
	d := &Daemon{aetherBinaryPath: "/app/lib/aether"}
	if err := d.SetLocation(WarpLocation); err != nil {
		t.Fatalf("SetLocation(WARP): %v", err)
	}
	if !d.warpChosen.Load() {
		t.Fatal("temporary WARP choice was not enabled")
	}
	if got := d.config().Proxy.Country; got != "" {
		t.Fatalf("temporary WARP choice changed saved country to %q", got)
	}
}


func TestTurningProxyOffEndsTemporaryWARPChoice(t *testing.T) {
	d := &Daemon{}
	d.warpChosen.Store(true)
	d.setOn(false)
	if d.warpChosen.Load() {
		t.Fatal("turning the proxy off must clear the temporary WARP choice")
	}
}

func TestRepeatedOffDoesNotClearNewTemporaryWARPChoice(t *testing.T) {
	d := &Daemon{off: true}
	d.warpChosen.Store(true)
	d.setOn(false)
	if !d.warpChosen.Load() {
		t.Fatal("repeating Off while already off must not clear a newly chosen temporary WARP route")
	}
}


func TestWarpFailureCanHelpMatchesArmanPolicy(t *testing.T) {
	for _, tt := range []struct {
		code string
		want bool
	}{
		{proxy.FailureNoNetwork, true},
		{proxy.FailureUnreachable, true},
		{proxy.FailureOther, true},
		{proxy.FailureSignIn, false},
		{proxy.FailureQuota, false},
		{proxy.FailureNotEntitled, false},
		{proxy.FailureNoAccount, false},
		{proxy.FailureServer, false},
		{proxy.FailureLocationRefused, false},
		{proxy.FailureRefused, false},
	} {
		t.Run(tt.code, func(t *testing.T) {
			if got := warpFailureCanHelp(tt.code); got != tt.want {
				t.Fatalf("warpFailureCanHelp(%q) = %t, want %t", tt.code, got, tt.want)
			}
		})
	}
}

func TestWarpOptionsUseArmanDefaultMTU(t *testing.T) {
	if got := warpOptions(config.Warp{}, "").MTU; got != 1280 {
		t.Fatalf("default WARP MTU = %d, want Arman's 1280", got)
	}
	if got := warpOptions(config.Warp{MTU: 1360}, "").MTU; got != 1360 {
		t.Fatalf("explicit WARP MTU = %d, want 1360", got)
	}
}
