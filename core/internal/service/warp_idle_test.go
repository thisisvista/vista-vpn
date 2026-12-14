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
func (m *fakeWarpIdleManager) Running() bool    { return m.running }
func (m *fakeWarpIdleManager) TunnelReady() bool { return m.ready }

func newWarpIdleTestDaemon() *Daemon {
	return &Daemon{
		cfg:     config.Config{Warp: config.Warp{Mode: config.WarpModeFallback}},
		restart: make(chan struct{}, 1),
		stop:    make(chan struct{}),
	}
}

func TestWarpIdleHoldReusesReadyTunnelAfterRestart(t *testing.T) {
	oldConnected := warpIdleNetworkConnected
	warpIdleNetworkConnected = func() bool { return true }
	defer func() { warpIdleNetworkConnected = oldConnected }()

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
	oldConnected := warpIdleNetworkConnected
	warpIdleNetworkConnected = func() bool { return true }
	defer func() { warpIdleNetworkConnected = oldConnected }()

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

func TestWarpIdleHoldStopsTunnelOnShutdown(t *testing.T) {
	d := newWarpIdleTestDaemon()
	manager := &fakeWarpIdleManager{running: true, ready: true}
	d.stop <- struct{}{}

	restart, keep := d.waitWhileOffWithWarp(manager)
	if restart || keep {
		t.Fatalf("waitWhileOffWithWarp() = (%t, %t), want (false, false)", restart, keep)
	}
	if !manager.stopped {
		t.Fatal("WARP manager was not stopped during shutdown")
	}
}
