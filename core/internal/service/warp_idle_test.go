package service

import (
	"testing"
	"time"

	"github.com/thisisvista/vista-vpn/core/internal/config"
)

type fakeWarpIdleManager struct {
	running bool
	ready   bool
	stopped bool
}

func (m *fakeWarpIdleManager) Stop() error {
	m.stopped = true
	m.running = false
	m.ready = false
	return nil
}
func (m *fakeWarpIdleManager) Running() bool     { return m.running }
func (m *fakeWarpIdleManager) TunnelReady() bool { return m.ready }

func newWarpIdleTestDaemon() *Daemon {
	return &Daemon{
		cfg:     config.Config{Warp: config.Warp{Mode: config.WarpModeFallback}},
		restart: make(chan struct{}, 1),
		stop:    make(chan struct{}),
	}
}

func withWarpIdleNetwork(t *testing.T, connected bool) {
	t.Helper()
	oldConnected := warpIdleNetworkConnected
	warpIdleNetworkConnected = func() bool { return connected }
	t.Cleanup(func() { warpIdleNetworkConnected = oldConnected })
}

func startWarpIdleWait(d *Daemon, manager *fakeWarpIdleManager) <-chan [2]bool {
	result := make(chan [2]bool, 1)
	go func() {
		restart, keep := d.waitWhileOffWithWarp(manager)
		result <- [2]bool{restart, keep}
	}()
	// Let waitWhileOffWithWarp capture its initial config and network identity
	// before the test changes either value.
	time.Sleep(10 * time.Millisecond)
	return result
}

func TestWarpIdleHoldReusesReadyTunnelAfterRestart(t *testing.T) {
	withWarpIdleNetwork(t, true)

	d := newWarpIdleTestDaemon()
	manager := &fakeWarpIdleManager{running: true, ready: true}
	d.restart <- struct{}{}

	restart, keep := d.waitWhileOffWithWarp(manager)
	if !restart || !keep {
		t.Fatalf("waitWhileOffWithWarp() = (%t, %t), want (true, true)", restart, keep)
	}
	if manager.stopped {
		t.Fatal("ready WARP manager was stopped instead of reused")
	}
}

func TestWarpIdleHoldStopsTunnelWhenSettingsChange(t *testing.T) {
	withWarpIdleNetwork(t, true)

	d := newWarpIdleTestDaemon()
	manager := &fakeWarpIdleManager{running: true, ready: true}
	result := startWarpIdleWait(d, manager)
	d.mu.Lock()
	d.cfg.Warp.SNI = "changed.example"
	d.mu.Unlock()
	d.restart <- struct{}{}

	got := <-result
	if !got[0] || got[1] {
		t.Fatalf("waitWhileOffWithWarp() = (%t, %t), want (true, false)", got[0], got[1])
	}
	if !manager.stopped {
		t.Fatal("WARP manager was not stopped after its settings changed")
	}
}

func TestWarpIdleHoldStopsTunnelWhenNetworkIdentityChanges(t *testing.T) {
	withWarpIdleNetwork(t, true)

	d := newWarpIdleTestDaemon()
	manager := &fakeWarpIdleManager{running: true, ready: true}
	result := startWarpIdleWait(d, manager)
	d.networkIdentityMu.Lock()
	d.networkIdentity = "wifi-b"
	d.networkIdentityMu.Unlock()
	d.restart <- struct{}{}

	got := <-result
	if !got[0] || got[1] {
		t.Fatalf("waitWhileOffWithWarp() = (%t, %t), want (true, false)", got[0], got[1])
	}
	if !manager.stopped {
		t.Fatal("WARP manager was not stopped after the network changed")
	}
}

func TestWarpIdleHoldStopsTunnelWhenTunnelIsNotReady(t *testing.T) {
	withWarpIdleNetwork(t, true)

	d := newWarpIdleTestDaemon()
	manager := &fakeWarpIdleManager{running: true, ready: false}
	d.restart <- struct{}{}

	restart, keep := d.waitWhileOffWithWarp(manager)
	if !restart || keep {
		t.Fatalf("waitWhileOffWithWarp() = (%t, %t), want (true, false)", restart, keep)
	}
	if !manager.stopped {
		t.Fatal("unready WARP manager was not stopped")
	}
}

func TestWarpIdleHoldStopsTunnelWhenNetworkIsDisconnected(t *testing.T) {
	withWarpIdleNetwork(t, false)

	d := newWarpIdleTestDaemon()
	manager := &fakeWarpIdleManager{running: true, ready: true}
	d.restart <- struct{}{}

	restart, keep := d.waitWhileOffWithWarp(manager)
	if !restart || keep {
		t.Fatalf("waitWhileOffWithWarp() = (%t, %t), want (true, false)", restart, keep)
	}
	if !manager.stopped {
		t.Fatal("WARP manager was not stopped while offline")
	}
}

func TestWarpIdleHoldStopsTunnelOnShutdown(t *testing.T) {
	d := newWarpIdleTestDaemon()
	manager := &fakeWarpIdleManager{running: true, ready: true}
	close(d.stop)

	restart, keep := d.waitWhileOffWithWarp(manager)
	if restart || keep {
		t.Fatalf("waitWhileOffWithWarp() = (%t, %t), want (false, false)", restart, keep)
	}
	if !manager.stopped {
		t.Fatal("WARP manager was not stopped during shutdown")
	}
}
