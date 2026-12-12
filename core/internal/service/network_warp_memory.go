package service

import (
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/thisisvista/vista-vpn/core/internal/securefile"
)

const networkWarpMemoryFile = "network-warp.json"
const maxRememberedNetworks = 32

type networkWarpMethod struct {
	Way       string    `json:"way"`
	UpdatedAt time.Time `json:"updated_at"`
}

type networkWarpMemory struct {
	Version  int                            `json:"version"`
	Networks map[string]time.Time           `json:"networks"`
	Methods  map[string]networkWarpMethod   `json:"methods,omitempty"`
}

func validNetworkIdentity(identity string) bool {
	if len(identity) != 64 {
		return false
	}
	_, err := hex.DecodeString(identity)
	return err == nil
}

func validRememberedWarpWay(way string) bool {
	switch way {
	case "sni", "plain", "fragment", "fragment-fine":
		return true
	default:
		return false
	}
}

func (d *Daemon) currentNetworkIdentity() string {
	d.networkIdentityMu.RLock()
	defer d.networkIdentityMu.RUnlock()
	return d.networkIdentity
}

func (d *Daemon) readNetworkWarpMemory() networkWarpMemory {
	memory := networkWarpMemory{
		Version: 1,
		Networks: make(map[string]time.Time),
		Methods: make(map[string]networkWarpMethod),
	}
	data, err := os.ReadFile(filepath.Join(d.paths.Dir, networkWarpMemoryFile))
	if err != nil {
		return memory
	}
	var saved networkWarpMemory
	if json.Unmarshal(data, &saved) != nil || saved.Version != 1 {
		return memory
	}
	if saved.Networks != nil {
		memory.Networks = saved.Networks
	}
	if saved.Methods != nil {
		memory.Methods = saved.Methods
	}
	return memory
}

func (d *Daemon) writeNetworkWarpMemory(memory networkWarpMemory) {
	data, err := json.Marshal(memory)
	if err != nil {
		return
	}
	_ = securefile.WritePrivate(filepath.Join(d.paths.Dir, networkWarpMemoryFile), data)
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

	memory := d.readNetworkWarpMemory()
	memory.Networks[identity] = time.Now().UTC()
	d.pruneNetworkWarpMemory(&memory)
	d.writeNetworkWarpMemory(memory)
}

// rememberedCurrentNetworkWarpWay returns the last successfully established
// automatic method for this network. Invalid or stale entries are ignored.
func (d *Daemon) rememberedCurrentNetworkWarpWay() string {
	identity := d.currentNetworkIdentity()
	if !validNetworkIdentity(identity) {
		return ""
	}
	memory := d.readNetworkWarpMemory()
	entry, ok := memory.Methods[identity]
	if !ok || !validRememberedWarpWay(entry.Way) {
		return ""
	}
	return entry.Way
}

// rememberCurrentNetworkWarpWay persists only the confirmed working method,
// keyed by the SHA-256 network fingerprint. It never stores raw SSID/carrier
// names, gateway addresses, DNS values, or public IPs.
func (d *Daemon) rememberCurrentNetworkWarpWay(way string) {
	if !validRememberedWarpWay(way) {
		return
	}
	identity := d.currentNetworkIdentity()
	if !validNetworkIdentity(identity) {
		return
	}
	d.networkMemoryMu.Lock()
	defer d.networkMemoryMu.Unlock()

	memory := d.readNetworkWarpMemory()
	if memory.Methods == nil {
		memory.Methods = make(map[string]networkWarpMethod)
	}
	now := time.Now().UTC()
	memory.Methods[identity] = networkWarpMethod{Way: way, UpdatedAt: now}
	memory.Networks[identity] = now
	d.pruneNetworkWarpMemory(&memory)
	d.writeNetworkWarpMemory(memory)
}

func (d *Daemon) pruneNetworkWarpMemory(memory *networkWarpMemory) {
	type entry struct {
		key string
		at  time.Time
	}
	if len(memory.Networks) > maxRememberedNetworks {
		entries := make([]entry, 0, len(memory.Networks))
		for key, at := range memory.Networks {
			entries = append(entries, entry{key, at})
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].at.Before(entries[j].at) })
		for _, old := range entries[:len(entries)-maxRememberedNetworks] {
			delete(memory.Networks, old.key)
			delete(memory.Methods, old.key)
		}
	}
	if len(memory.Methods) > maxRememberedNetworks {
		entries := make([]entry, 0, len(memory.Methods))
		for key, method := range memory.Methods {
			entries = append(entries, entry{key, method.UpdatedAt})
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].at.Before(entries[j].at) })
		for _, old := range entries[:len(entries)-maxRememberedNetworks] {
			delete(memory.Methods, old.key)
		}
	}
}
