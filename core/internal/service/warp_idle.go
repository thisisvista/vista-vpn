package service

import (
	"time"

	"github.com/thisisvista/vista-vpn/core/internal/config"
	"github.com/thisisvista/vista-vpn/core/internal/logx"
	"github.com/thisisvista/vista-vpn/core/internal/netstate"
	"github.com/thisisvista/vista-vpn/core/internal/warp"
)

const (
	warpIdleGrace = 5 * time.Minute
	warpIdleCheck = 2 * time.Second
)

var warpIdleNetworkConnected = netstate.Connected

type warpIdleManager interface {
	Stop() error
	Running() bool
	TunnelReady() bool
}

// waitWhileOffWithWarp keeps an already-ready WARP tunnel for a short grace
// period after the proxy is switched off. It never searches for a gateway
// while off, and drops the sidecar immediately on network/config changes,
// tunnel loss, expiry, or service shutdown.
func (d *Daemon) waitWhileOffWithWarp(manager warpIdleManager) (restart, keep bool) {
	return d.waitWhileOffWithWarpSnapshot(manager, nil)
}

// waitWhileOffWithWarpSnapshot exposes the snapshot boundary to deterministic
// tests; production callers pass nil and do not observe the signal.
func (d *Daemon) waitWhileOffWithWarpSnapshot(manager warpIdleManager, snapshotReady chan<- struct{}) (restart, keep bool) {
	if manager == nil {
		return d.waitWhileOff(), false
	}
	initial := d.config()
	identity := d.currentNetworkIdentity()
	if snapshotReady != nil {
		close(snapshotReady)
	}
	deadline := time.Now().Add(warpIdleGrace)
	ticker := time.NewTicker(warpIdleCheck)
	defer ticker.Stop()

	stop := func(reason string) {
		logx.Info("WARP idle hold ended: %s", reason)
		if err := manager.Stop(); err != nil && err != warp.ErrNotRunning {
			logx.Warn("stopping idle WARP engine failed: %s", logx.Err(err))
		}
	}
	valid := func() bool {
		current := d.config()
		return current.Warp.Mode != config.WarpModeOff &&
			current.Network == initial.Network &&
			current.Warp == initial.Warp &&
			d.currentNetworkIdentity() == identity &&
			warpIdleNetworkConnected() &&
			manager.Running() && manager.TunnelReady()
	}

	for {
		select {
		case <-d.restart:
			// Arman's notification Restart discards an idle WARP instance
			// instead of carrying it into the newly created engine.
			if d.restartDropIdleWarp.Swap(false) {
				stop("the user requested a fresh connection restart")
				return true, false
			}
			if valid() {
				logx.Info("WARP idle hold reused after proxy was turned on")
				return true, true
			}
			stop("the proxy settings or network changed, or its tunnel is no longer ready")
			return true, false
		case <-d.stop:
			stop("the service is shutting down")
			return false, false
		case <-ticker.C:
			switch {
			case time.Now().After(deadline):
				stop("the five-minute grace period expired")
				return d.waitWhileOff(), false
			case !valid():
				stop("the network, WARP settings, or tunnel changed while the proxy was off")
				return d.waitWhileOff(), false
			}
		}
	}
}
