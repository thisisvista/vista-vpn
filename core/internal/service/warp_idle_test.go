package service

import (
	"testing"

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
	d.mu.Lock()
	d.cfg.Warp.SNI = "changed.example"
	d.mu.Unlock()
	d.restart <- struct{}{}

	restart, keep := d.waitWhileOffWithWarp(manager)
	if !restart || keep {
		t.Fatalf("waitWhileOffWithWarp() = (%t, %t), want (true, false)", restart, keep)
	}
	if !manager.stopped {
		t.Fatal("WARP manager was not stopped after its settings changed")
	}
}

func TestWarpIdleHoldStopsTunnelWhenNetworkIdentityChanges(t *testing.T) {
	withWarpIdleNetwork(t, true)

	d := newWarpIdleTestDaemon()
	manager := &fakeWarpIdleManager{running: true, ready: true}
	d.networkIdentity = "wifi-b"
	d.restart <- struct{}{}

	restart, keep := d.waitWhileOffWithWarp(manager)
	if !restart || keep {
		t.Fatalf("waitWhileOffWithWarp() = (%t, %t), want (true, false)", restart, keep)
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
