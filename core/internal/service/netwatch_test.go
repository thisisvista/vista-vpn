package service

import (
	"strings"
	"sync"
	"testing"
	"time"
)

// A computer's network changing counts as a change, as the phone's report
// does; the same reading does not.
func TestWatchNetworkSeesAChange(t *testing.T) {
	var mu sync.Mutex
	reading := "Wi-Fi=192.168.1.100,gw 192.168.1.1"
	oldNow, oldInterval := networkNow, networkWatchInterval
	networkNow = func() (string, bool) {
		mu.Lock()
		defer mu.Unlock()
		return reading, true
	}
	networkWatchInterval = 10 * time.Millisecond
	t.Cleanup(func() { networkNow, networkWatchInterval = oldNow, oldInterval })

	d := newTestDaemon(t)
	go d.watchNetwork()
	t.Cleanup(func() { d.stopOnce.Do(func() { close(d.stop) }) })

	time.Sleep(60 * time.Millisecond)
	if n := d.networkChanges.Load(); n != 0 {
		t.Fatalf("%d changes without one", n)
	}
	mu.Lock()
	reading = "Ethernet=10.0.0.5,gw 10.0.0.1"
	mu.Unlock()
	waitForCondition(t, 2*time.Second, func() bool { return d.networkChanges.Load() == 1 })
	view, err := d.StatusView()
	if err != nil || view.NetworkChangedAt.IsZero() {
		t.Fatalf("the change is not in the status: %v", err)
	}
}


func TestNetworkChangedWithIdentityCanForceSameFingerprint(t *testing.T) {
	d := newTestDaemon(t)
	identity := strings.Repeat("a", 64)

	d.NetworkChangedWithIdentity(true, identity)
	if got := d.networkChanges.Load(); got != 1 {
		t.Fatalf("initial identity change count = %d, want 1", got)
	}
	d.NetworkChangedWithIdentityAndForce(true, identity, false)
	if got := d.networkChanges.Load(); got != 1 {
		t.Fatalf("unchanged identity without force count = %d, want 1", got)
	}
	d.NetworkChangedWithIdentityAndForce(true, identity, true)
	if got := d.networkChanges.Load(); got != 2 {
		t.Fatalf("forced same-identity transition count = %d, want 2", got)
	}
}


func TestNetworkReconnectRebuildsAfterTwoDirectFailures(t *testing.T) {
	failed, rebuild := nextNetworkReconnectFailure(0, true)
	if failed != 1 || rebuild {
		t.Fatalf("first Direct reconnect failure = (%d, %v), want (1, false)", failed, rebuild)
	}
	failed, rebuild = nextNetworkReconnectFailure(failed, true)
	if failed != 2 || !rebuild {
		t.Fatalf("second Direct reconnect failure = (%d, %v), want (2, true)", failed, rebuild)
	}
}

func TestNetworkReconnectDoesNotCountNonRetryableSessionFailure(t *testing.T) {
	failed, rebuild := nextNetworkReconnectFailure(1, false)
	if failed != 1 || rebuild {
		t.Fatalf("non-retryable session failure = (%d, %v), want (1, false)", failed, rebuild)
	}
}

func TestNetworkReconnectRebuildsScopedWarpRouteForNewNetwork(t *testing.T) {
	tests := []struct {
		name string
		mode string
		warpOnly bool
		scoped bool
		want bool
	}{
		{"Automatic WARP route", "fallback", false, true, true},
		{"Automatic Direct route", "fallback", false, false, false},
		{"explicit WARP Only", "only", true, true, false},
		{"WARP disabled", "off", false, true, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := shouldRebuildWarpRouteOnNetworkChange(tt.mode, tt.warpOnly, tt.scoped); got != tt.want {
				t.Fatalf("shouldRebuildWarpRouteOnNetworkChange(%q, %v, %v) = %v, want %v", tt.mode, tt.warpOnly, tt.scoped, got, tt.want)
			}
		})
	}
}
