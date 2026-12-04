package service

import (
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/thisisvista/vista-vpn/core/internal/securefile"
)

const networkWarpMemoryFile = "network-warp.json"
const maxRememberedNetworks = 32

type networkWarpMemory struct {
	Version  int                  `json:"version"`
	Networks map[string]time.Time `json:"networks"`
}

func validNetworkIdentity(identity string) bool {
	if len(identity) != 64 {
		return false
	}
	_, err := hex.DecodeString(identity)
	return err == nil
}

func (d *Daemon) currentNetworkIdentity() string {
	d.networkIdentityMu.RLock()
	defer d.networkIdentityMu.RUnlock()
	return d.networkIdentity
}

func (d *Daemon) networkNeedsWarp() bool {
	identity := d.currentNetworkIdentity()
	if !validNetworkIdentity(identity) {
		return false
	}
	data, err := os.ReadFile(filepath.Join(d.paths.Dir, networkWarpMemoryFile))
	if err != nil {
		return false
	}
	var memory networkWarpMemory
	if json.Unmarshal(data, &memory) != nil || memory.Version != 1 {
		return false
	}
	_, ok := memory.Networks[identity]
	return ok
}

// rememberCurrentNetworkNeedsWarp stores only Android's SHA-256 fingerprint,
// never the gateway, DNS addresses, SSID, or public IP. The file is private
// to this app and bounded to the 32 most recently observed networks.
func (d *Daemon) rememberCurrentNetworkNeedsWarp() {
	identity := d.currentNetworkIdentity()
	if !validNetworkIdentity(identity) {
		return
	}
	d.networkMemoryMu.Lock()
	defer d.networkMemoryMu.Unlock()

	path := filepath.Join(d.paths.Dir, networkWarpMemoryFile)
	memory := networkWarpMemory{Version: 1, Networks: make(map[string]time.Time)}
	if data, err := os.ReadFile(path); err == nil {
		var saved networkWarpMemory
		if json.Unmarshal(data, &saved) == nil && saved.Version == 1 && saved.Networks != nil {
			memory = saved
		}
	}
	memory.Networks[identity] = time.Now().UTC()
	if len(memory.Networks) > maxRememberedNetworks {
		type entry struct {
			key string
			at  time.Time
		}
		entries := make([]entry, 0, len(memory.Networks))
		for key, at := range memory.Networks {
			entries = append(entries, entry{key, at})
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].at.Before(entries[j].at) })
		for _, old := range entries[:len(entries)-maxRememberedNetworks] {
			delete(memory.Networks, old.key)
		}
	}
	data, err := json.Marshal(memory)
	if err != nil {
		return
	}
	if err := securefile.WritePrivate(path, data); err != nil {
		// A memory-write failure must never affect the VPN connection.
		return
	}
}
