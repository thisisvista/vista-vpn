package service

import (
	"encoding/hex"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/thisisvista/vista-vpn/core/internal/securefile"
	"github.com/thisisvista/vista-vpn/core/internal/warp"
)

const networkWarpMemoryFile = "network-warp.json"
const maxRememberedNetworks = 32
const maxRememberedGateways = 24
const rememberedGatewayMissLimit = 3
const rememberedGatewayAge = 30 * 24 * time.Hour
const rememberedWarpNeedAge = 24 * time.Hour

type networkWarpMethod struct {
	Way       string    `json:"way"`
	UpdatedAt time.Time `json:"updated_at"`
}

type networkWarpNeed struct {
	Count     int       `json:"count"`
	UpdatedAt time.Time `json:"updated_at"`
}

type networkWarpGateway struct {
	Address  string    `json:"address"`
	WorkedAt time.Time `json:"worked_at"`
	Missed   int       `json:"missed,omitempty"`
	Profile  string    `json:"profile,omitempty"`
	Carrier  string    `json:"carrier,omitempty"`
}

type networkWarpSNI struct { Name string `json:"name"`; UpdatedAt time.Time `json:"updated_at"` }

const rememberedOperatorSNIAge = 30 * 24 * time.Hour
const maxRememberedOperators = 32

type networkWarpMemory struct {
	Version  int                             `json:"version"`
	Networks map[string]time.Time            `json:"networks"`
	Methods  map[string]networkWarpMethod    `json:"methods,omitempty"`
	Gateways map[string][]networkWarpGateway `json:"gateways,omitempty"`
	OperatorSNIs map[string]networkWarpSNI `json:"operator_snis,omitempty"`
	OperatorMethods map[string]networkWarpMethod `json:"operator_methods,omitempty"`
	OperatorGateways map[string][]networkWarpGateway `json:"operator_gateways,omitempty"`
	OperatorNeeds    map[string]networkWarpNeed       `json:"operator_needs,omitempty"`
	DirectNetworks    map[string]time.Time             `json:"direct_networks,omitempty"`
	OperatorDirect    map[string]time.Time             `json:"operator_direct,omitempty"`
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
		Gateways: make(map[string][]networkWarpGateway),
		OperatorSNIs: make(map[string]networkWarpSNI),
		OperatorMethods: make(map[string]networkWarpMethod),
		OperatorGateways: make(map[string][]networkWarpGateway),
		OperatorNeeds: make(map[string]networkWarpNeed),
		DirectNetworks: make(map[string]time.Time),
		OperatorDirect: make(map[string]time.Time),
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
	if saved.Gateways != nil {
		memory.Gateways = saved.Gateways
	}
	if saved.OperatorSNIs != nil { memory.OperatorSNIs = saved.OperatorSNIs }
	if saved.OperatorMethods != nil { memory.OperatorMethods = saved.OperatorMethods }
	if saved.OperatorGateways != nil { memory.OperatorGateways = saved.OperatorGateways }
	if saved.OperatorNeeds != nil { memory.OperatorNeeds = saved.OperatorNeeds }
	if saved.DirectNetworks != nil { memory.DirectNetworks = saved.DirectNetworks }
	if saved.OperatorDirect != nil { memory.OperatorDirect = saved.OperatorDirect }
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
	recordedAt, ok := memory.Networks[identity]
	if !ok || recordedAt.IsZero() {
		return false
	}
	age := time.Since(recordedAt)
	// Match Arman's 24-hour direct-failure memory: a network that once
	// needed WARP must be tried Direct-first again after the recovery window.
	return age >= 0 && age <= rememberedWarpNeedAge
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
	if !ok || !validRememberedWarpWay(entry.Way) || entry.Way == "plain" {
		// Arman deliberately forgets a remembered plain method: next time,
		// Auto starts from SNI again because plain may no longer fit the path.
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
	// A successful WARP prewarm is not evidence that Direct failed.
	// Only rememberCurrentNetworkNeedsWarp records a network as requiring WARP.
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
			delete(memory.Gateways, old.key)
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



func validRememberedOperatorSNI(name string) bool {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 253 || !strings.Contains(name, ".") { return false }
	for _, label := range strings.Split(name, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' { return false }
		for _, r := range label {
			if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-') { return false }
		}
	}
	return true
}

func (d *Daemon) rememberedOperatorSNI(operatorKey string) string {
	if !validNetworkIdentity(operatorKey) { return "" }
	entry, ok := d.readNetworkWarpMemory().OperatorSNIs[operatorKey]
	if !ok || !validRememberedOperatorSNI(entry.Name) || entry.UpdatedAt.IsZero() { return "" }
	age := time.Since(entry.UpdatedAt)
	if age < 0 || age > rememberedOperatorSNIAge { return "" }
	return entry.Name
}
func (d *Daemon) rememberOperatorSNI(operatorKey, name string) {
	if !validNetworkIdentity(operatorKey) || !validRememberedOperatorSNI(name) { return }
	d.networkMemoryMu.Lock()
	defer d.networkMemoryMu.Unlock()
	memory := d.readNetworkWarpMemory()
	if memory.OperatorSNIs == nil { memory.OperatorSNIs = make(map[string]networkWarpSNI) }
	memory.OperatorSNIs[operatorKey] = networkWarpSNI{Name:name, UpdatedAt:time.Now().UTC()}
	if len(memory.OperatorSNIs) > maxRememberedOperators {
		type item struct { key string; at time.Time }
		items := make([]item,0,len(memory.OperatorSNIs))
		for key, entry := range memory.OperatorSNIs { items=append(items,item{key,entry.UpdatedAt}) }
		sort.Slice(items,func(i,j int) bool { return items[i].at.Before(items[j].at) })
		for _, old := range items[:len(items)-maxRememberedOperators] { delete(memory.OperatorSNIs,old.key) }
	}
	d.writeNetworkWarpMemory(memory)
}

// validRememberedGateway accepts only literal IP:port endpoints from Aether.
func validRememberedGateway(address string) bool {
	host, port, err := net.SplitHostPort(strings.TrimSpace(address))
	if err != nil || net.ParseIP(host) == nil {
		return false
	}
	n, err := strconv.Atoi(port)
	return err == nil && n > 0 && n <= 65535
}

// mergePreferredWarpGateways keeps the freshest current-network endpoints first,
// while reserving room for gateways proven on the same operator. A stale
// network-specific entry must not hide a working gateway learned on mobile
// data or another network from the same operator.
func mergePreferredWarpGateways(current, operator []string) []string {
	const maxPreferred = 8
	const maxCurrentFirst = 4

	out := make([]string, 0, maxPreferred)
	seen := make(map[string]bool, maxPreferred)
	appendValid := func(values []string, limit int) {
		added := 0
		for _, address := range values {
			if len(out) >= maxPreferred {
				return
			}
			if !validRememberedGateway(address) || seen[address] {
				continue
			}
			seen[address] = true
			out = append(out, address)
			added++
			if len(out) == maxPreferred || added == limit {
				return
			}
		}
	}
	appendValid(current, maxCurrentFirst)
	appendValid(operator, maxPreferred)
	appendValid(current, maxPreferred)
	return out
}

// rememberedCurrentNetworkWarpGateways returns recent, validated gateways
// for this network only, newest first. The list is bounded before Aether uses it.
func (d *Daemon) rememberedCurrentNetworkWarpGateways() []string {
	identity := d.currentNetworkIdentity()
	if !validNetworkIdentity(identity) {
		return nil
	}
	memory := d.readNetworkWarpMemory()
	entries := memory.Gateways[identity]
	now := time.Now().UTC()
	out := make([]string, 0, min(len(entries), 8))
	for _, entry := range entries {
		if !validRememberedGateway(entry.Address) || entry.WorkedAt.IsZero() || now.Sub(entry.WorkedAt) > rememberedGatewayAge || entry.Missed >= rememberedGatewayMissLimit {
			continue
		}
		out = append(out, entry.Address)
		if len(out) == 8 {
			break
		}
	}
	return out
}

func (d *Daemon) rememberedCurrentNetworkWarpGatewayProfile() (profile, carrier string) {
	identity := d.currentNetworkIdentity()
	if !validNetworkIdentity(identity) {
		return "", ""
	}
	now := time.Now().UTC()
	for _, entry := range d.readNetworkWarpMemory().Gateways[identity] {
		age := now.Sub(entry.WorkedAt)
		if validRememberedGateway(entry.Address) && !entry.WorkedAt.IsZero() &&
			age >= 0 && age <= rememberedGatewayAge && entry.Missed < rememberedGatewayMissLimit &&
			(entry.Profile != "" || entry.Carrier != "") {
			return entry.Profile, entry.Carrier
		}
	}
	return "", ""
}

// recordCurrentNetworkWarpGatewayCheck mirrors Arman's gateway strike policy:
// every completed bounded preflight records nonresponding gateways, even when
// the entire remembered set is silent. A gateway is removed after three
// consecutive misses; a later successful handshake resets its miss count.
func (d *Daemon) recordCurrentNetworkWarpGatewayCheck(answered, silent []string) {
	if len(answered) == 0 && len(silent) == 0 {
		return
	}
	identity := d.currentNetworkIdentity()
	if !validNetworkIdentity(identity) {
		return
	}
	d.networkMemoryMu.Lock()
	defer d.networkMemoryMu.Unlock()

	memory := d.readNetworkWarpMemory()
	entries := memory.Gateways[identity]
	for i := range entries {
		switch {
		case containsString(answered, entries[i].Address):
			entries[i].Missed = 0
		case containsString(silent, entries[i].Address):
			entries[i].Missed++
		}
	}
	kept := entries[:0]
	for _, entry := range entries {
		if entry.Missed < rememberedGatewayMissLimit {
			kept = append(kept, entry)
		}
	}
	memory.Gateways[identity] = kept
	d.writeNetworkWarpMemory(memory)
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

// rememberCurrentNetworkWarpSession records a confirmed Aether gateway for
// the current network. Only automatic method choices are remembered; explicit
// user-selected ways are never overwritten.
func (d *Daemon) rememberCurrentNetworkWarpSession(way string, info warp.Info, rememberWay bool) {
	identity := d.currentNetworkIdentity()
	if !validNetworkIdentity(identity) {
		return
	}
	d.networkMemoryMu.Lock()
	defer d.networkMemoryMu.Unlock()

	memory := d.readNetworkWarpMemory()
	now := time.Now().UTC()
	if validRememberedGateway(info.Gateway) {
		if memory.Gateways == nil {
			memory.Gateways = make(map[string][]networkWarpGateway)
		}
		entries := memory.Gateways[identity]
		updated := false
		for i := range entries {
			if entries[i].Address == info.Gateway {
				entries[i].WorkedAt = now
				entries[i].Missed = 0
				if info.Profile != "" { entries[i].Profile = info.Profile }
				if info.Carrier != "" { entries[i].Carrier = info.Carrier }
				updated = true
				break
			}
		}
		if !updated {
			entries = append(entries, networkWarpGateway{
				Address: info.Gateway, WorkedAt: now, Profile: info.Profile, Carrier: info.Carrier,
			})
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].WorkedAt.After(entries[j].WorkedAt) })
		if len(entries) > maxRememberedGateways {
			entries = entries[:maxRememberedGateways]
		}
		memory.Gateways[identity] = entries
	}
	if rememberWay && validRememberedWarpWay(way) {
		if memory.Methods == nil {
			memory.Methods = make(map[string]networkWarpMethod)
		}
		memory.Methods[identity] = networkWarpMethod{Way: way, UpdatedAt: now}
	}
	d.pruneNetworkWarpMemory(&memory)
	d.writeNetworkWarpMemory(memory)
}

 
// forgetCurrentNetworkNeedsWarp clears the fallback preference after a real
// successful Direct connection. Method and gateway history remain available.
func (d *Daemon) forgetCurrentNetworkNeedsWarp() {
	identity := d.currentNetworkIdentity()
	if !validNetworkIdentity(identity) {
		return
	}
	d.networkMemoryMu.Lock()
	defer d.networkMemoryMu.Unlock()
	memory := d.readNetworkWarpMemory()
	if _, ok := memory.Networks[identity]; !ok {
		return
	}
	delete(memory.Networks, identity)
	d.writeNetworkWarpMemory(memory)
}


// rememberedOperatorWarpWay reuses the last confirmed automatic connection
// method across networks belonging to the same operator.
func (d *Daemon) rememberedOperatorWarpWay(operatorKey string) string {
	if !validNetworkIdentity(operatorKey) { return "" }
	entry, ok := d.readNetworkWarpMemory().OperatorMethods[operatorKey]
	if !ok || !validRememberedWarpWay(entry.Way) || entry.Way == "plain" || entry.UpdatedAt.IsZero() { return "" }
	age := time.Since(entry.UpdatedAt)
	if age < 0 || age > rememberedOperatorSNIAge { return "" }
	return entry.Way
}

// rememberedOperatorWarpGateways returns recent verified gateways for this
// operator, allowing a new Wi-Fi or mobile network on the same ASN to reuse them.
func (d *Daemon) rememberedOperatorWarpGateways(operatorKey string) []string {
	if !validNetworkIdentity(operatorKey) { return nil }
	entries := d.readNetworkWarpMemory().OperatorGateways[operatorKey]
	now := time.Now().UTC()
	out := make([]string, 0, min(len(entries), 8))
	for _, entry := range entries {
		age := now.Sub(entry.WorkedAt)
		if validRememberedGateway(entry.Address) && !entry.WorkedAt.IsZero() &&
			age >= 0 && age <= rememberedGatewayAge && entry.Missed < rememberedGatewayMissLimit {
			out = append(out, entry.Address)
			if len(out) == 8 { break }
		}
	}
	return out
}

func (d *Daemon) rememberedOperatorWarpGatewayProfile(operatorKey string) (profile, carrier string) {
	if !validNetworkIdentity(operatorKey) { return "", "" }
	now := time.Now().UTC()
	for _, entry := range d.readNetworkWarpMemory().OperatorGateways[operatorKey] {
		age := now.Sub(entry.WorkedAt)
		if validRememberedGateway(entry.Address) && !entry.WorkedAt.IsZero() &&
			age >= 0 && age <= rememberedGatewayAge && entry.Missed < rememberedGatewayMissLimit &&
			(entry.Profile != "" || entry.Carrier != "") {
			return entry.Profile, entry.Carrier
		}
	}
	return "", ""
}

// rememberOperatorWarpSession stores successful method and gateway history
// under the one-way operator key, never the raw ASN, ISP, or public IP.
func (d *Daemon) rememberOperatorWarpSession(operatorKey, way string, info warp.Info, rememberWay bool) {
	if !validNetworkIdentity(operatorKey) { return }
	d.networkMemoryMu.Lock()
	defer d.networkMemoryMu.Unlock()
	memory := d.readNetworkWarpMemory()
	now := time.Now().UTC()
	if rememberWay && validRememberedWarpWay(way) {
		if memory.OperatorMethods == nil { memory.OperatorMethods = make(map[string]networkWarpMethod) }
		memory.OperatorMethods[operatorKey] = networkWarpMethod{Way: way, UpdatedAt: now}
	}
	if validRememberedGateway(info.Gateway) {
		if memory.OperatorGateways == nil { memory.OperatorGateways = make(map[string][]networkWarpGateway) }
		entries := memory.OperatorGateways[operatorKey]
		found := false
		for i := range entries {
			if entries[i].Address == info.Gateway {
				entries[i].WorkedAt, entries[i].Missed, found = now, 0, true
				if info.Profile != "" { entries[i].Profile = info.Profile }
				if info.Carrier != "" { entries[i].Carrier = info.Carrier }
				break
			}
		}
		if !found {
			entries = append(entries, networkWarpGateway{
				Address: info.Gateway, WorkedAt: now, Profile: info.Profile, Carrier: info.Carrier,
			})
		}
		sort.Slice(entries, func(i,j int) bool { return entries[i].WorkedAt.After(entries[j].WorkedAt) })
		if len(entries) > maxRememberedGateways { entries = entries[:maxRememberedGateways] }
		memory.OperatorGateways[operatorKey] = entries
	}
	d.pruneOperatorWarpMemory(&memory)
	d.writeNetworkWarpMemory(memory)
}

func (d *Daemon) pruneOperatorWarpMemory(memory *networkWarpMemory) {
	type item struct { key string; at time.Time }
	latest := make(map[string]time.Time)
	for key, entry := range memory.OperatorSNIs { latest[key] = entry.UpdatedAt }
	for key, entry := range memory.OperatorNeeds { if entry.UpdatedAt.After(latest[key]) { latest[key] = entry.UpdatedAt } }
	for key, at := range memory.OperatorDirect { if at.After(latest[key]) { latest[key] = at } }
	for key, entry := range memory.OperatorMethods { if entry.UpdatedAt.After(latest[key]) { latest[key] = entry.UpdatedAt } }
	for key, entries := range memory.OperatorGateways {
		for _, entry := range entries { if entry.WorkedAt.After(latest[key]) { latest[key] = entry.WorkedAt } }
	}
	if len(latest) <= maxRememberedOperators { return }
	items := make([]item,0,len(latest))
	for key, at := range latest { items=append(items,item{key,at}) }
	sort.Slice(items,func(i,j int) bool { return items[i].at.Before(items[j].at) })
	for _, old := range items[:len(items)-maxRememberedOperators] {
		delete(memory.OperatorSNIs,old.key)
		delete(memory.OperatorMethods,old.key)
		delete(memory.OperatorGateways,old.key)
		delete(memory.OperatorNeeds,old.key)
	}
}


// recordOperatorWarpGatewayCheck applies Arman's confirmed-miss policy to
// gateways shared by networks on the same operator.
func (d *Daemon) recordOperatorWarpGatewayCheck(operatorKey string, answered, silent []string) {
	if !validNetworkIdentity(operatorKey) || (len(answered) == 0 && len(silent) == 0) { return }
	d.networkMemoryMu.Lock()
	defer d.networkMemoryMu.Unlock()
	memory := d.readNetworkWarpMemory()
	entries := memory.OperatorGateways[operatorKey]
	for i := range entries {
		switch {
		case containsString(answered, entries[i].Address):
			entries[i].Missed = 0
		case containsString(silent, entries[i].Address):
			entries[i].Missed++
		}
	}
	kept := entries[:0]
	for _, entry := range entries {
		if entry.Missed < rememberedGatewayMissLimit { kept = append(kept, entry) }
	}
	memory.OperatorGateways[operatorKey] = kept
	d.writeNetworkWarpMemory(memory)
}


// operatorNeedsWarp mirrors Arman's 24-hour operator-level direct-failure
// memory. A successful WARP fallback is counted only after the fallback
// route itself connects; a later successful Direct connection clears it.
func (d *Daemon) operatorNeedsWarp(operatorKey string) bool {
	if !validNetworkIdentity(operatorKey) { return false }
	entry, ok := d.readNetworkWarpMemory().OperatorNeeds[operatorKey]
	if !ok || entry.Count <= 0 || entry.UpdatedAt.IsZero() { return false }
	age := time.Since(entry.UpdatedAt)
	return age >= 0 && age <= rememberedWarpNeedAge
}

func (d *Daemon) rememberOperatorNeedsWarp(operatorKey string) {
	if !validNetworkIdentity(operatorKey) { return }
	d.networkMemoryMu.Lock()
	defer d.networkMemoryMu.Unlock()
	memory := d.readNetworkWarpMemory()
	if memory.OperatorNeeds == nil { memory.OperatorNeeds = make(map[string]networkWarpNeed) }
	entry := memory.OperatorNeeds[operatorKey]
	if time.Since(entry.UpdatedAt) < 0 || time.Since(entry.UpdatedAt) > rememberedWarpNeedAge { entry.Count = 0 }
	entry.Count = min(entry.Count+1, 9)
	entry.UpdatedAt = time.Now().UTC()
	memory.OperatorNeeds[operatorKey] = entry
	d.pruneOperatorWarpMemory(&memory)
	d.writeNetworkWarpMemory(memory)
}

func (d *Daemon) forgetOperatorNeedsWarp(operatorKey string) {
	if !validNetworkIdentity(operatorKey) { return }
	d.networkMemoryMu.Lock()
	defer d.networkMemoryMu.Unlock()
	memory := d.readNetworkWarpMemory()
	if _, ok := memory.OperatorNeeds[operatorKey]; !ok { return }
	delete(memory.OperatorNeeds, operatorKey)
	d.writeNetworkWarpMemory(memory)
}


// Direct-route memory mirrors Arman's operator-aware WARP preference in the
// opposite direction: networks that repeatedly connect directly should not
// pay the cost of speculative WARP startup on every connection.
func (d *Daemon) networkPrefersDirect() bool {
	identity := d.currentNetworkIdentity()
	if !validNetworkIdentity(identity) { return false }
	at := d.readNetworkWarpMemory().DirectNetworks[identity]
	age := time.Since(at)
	return !at.IsZero() && age >= 0 && age <= rememberedWarpNeedAge
}

func (d *Daemon) operatorPrefersDirect(operatorKey string) bool {
	if !validNetworkIdentity(operatorKey) { return false }
	at := d.readNetworkWarpMemory().OperatorDirect[operatorKey]
	age := time.Since(at)
	return !at.IsZero() && age >= 0 && age <= rememberedWarpNeedAge
}

func (d *Daemon) rememberDirectRoute(operatorKey string) {
	identity := d.currentNetworkIdentity()
	if !validNetworkIdentity(identity) { identity = "" }
	if identity == "" && !validNetworkIdentity(operatorKey) { return }
	d.networkMemoryMu.Lock()
	defer d.networkMemoryMu.Unlock()
	memory := d.readNetworkWarpMemory()
	now := time.Now().UTC()
	if identity != "" {
		memory.DirectNetworks[identity] = now
		delete(memory.Networks, identity)
	}
	if validNetworkIdentity(operatorKey) {
		memory.OperatorDirect[operatorKey] = now
		delete(memory.OperatorNeeds, operatorKey)
	}
	pruneDirectRouteMemory(&memory)
	d.pruneNetworkWarpMemory(&memory)
	d.pruneOperatorWarpMemory(&memory)
	d.writeNetworkWarpMemory(memory)
}

func (d *Daemon) forgetDirectRoute(operatorKey string) {
	identity := d.currentNetworkIdentity()
	if !validNetworkIdentity(identity) && !validNetworkIdentity(operatorKey) { return }
	d.networkMemoryMu.Lock()
	defer d.networkMemoryMu.Unlock()
	memory := d.readNetworkWarpMemory()
	delete(memory.DirectNetworks, identity)
	if validNetworkIdentity(operatorKey) { delete(memory.OperatorDirect, operatorKey) }
	d.writeNetworkWarpMemory(memory)
}

func pruneDirectRouteMemory(memory *networkWarpMemory) {
	prune := func(entries map[string]time.Time) {
		for key, at := range entries {
			age := time.Since(at)
			if at.IsZero() || age < 0 || age > rememberedWarpNeedAge {
				delete(entries, key)
			}
		}
	}
	prune(memory.DirectNetworks)
	prune(memory.OperatorDirect)
	if len(memory.DirectNetworks) > maxRememberedNetworks {
		type item struct { key string; at time.Time }
		items := make([]item, 0, len(memory.DirectNetworks))
		for key, at := range memory.DirectNetworks { items = append(items, item{key, at}) }
		sort.Slice(items, func(i, j int) bool { return items[i].at.Before(items[j].at) })
		for _, old := range items[:len(items)-maxRememberedNetworks] { delete(memory.DirectNetworks, old.key) }
	}
	if len(memory.OperatorDirect) > maxRememberedOperators {
		type item struct { key string; at time.Time }
		items := make([]item, 0, len(memory.OperatorDirect))
		for key, at := range memory.OperatorDirect { items = append(items, item{key, at}) }
		sort.Slice(items, func(i, j int) bool { return items[i].at.Before(items[j].at) })
		for _, old := range items[:len(items)-maxRememberedOperators] { delete(memory.OperatorDirect, old.key) }
	}
}
