package service

import (
	"errors"
	"testing"

	"github.com/thisisvista/vista-vpn/core/internal/config"
)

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
