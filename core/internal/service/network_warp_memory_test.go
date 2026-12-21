package service

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/thisisvista/vista-vpn/core/internal/warp"
)

func TestNetworkWarpMemoryIsScopedToFingerprint(t *testing.T) {
	d := &Daemon{paths: DataPaths{Dir: t.TempDir()}, networkIdentity: strings.Repeat("a", 64)}
	d.rememberCurrentNetworkNeedsWarp()
	if !d.networkNeedsWarp() {
		t.Fatal("expected the recorded network to be remembered")
	}

	d.networkIdentityMu.Lock()
	d.networkIdentity = strings.Repeat("b", 64)
	d.networkIdentityMu.Unlock()
	if d.networkNeedsWarp() {
		t.Fatal("WARP history leaked to a different network")
	}
}

func TestNetworkWarpMemoryIgnoresUnknownIdentity(t *testing.T) {
	d := &Daemon{paths: DataPaths{Dir: t.TempDir()}}
	d.rememberCurrentNetworkNeedsWarp()
	if d.networkNeedsWarp() {
		t.Fatal("an unknown network must not be remembered")
	}
}

func TestValidNetworkIdentity(t *testing.T) {
	if !validNetworkIdentity(strings.Repeat("a", 64)) {
		t.Fatal("expected a SHA-256 hex fingerprint to be valid")
	}
	for _, invalid := range []string{"", "not-a-hash", strings.Repeat("z", 64), strings.Repeat("a", 63)} {
		if validNetworkIdentity(invalid) {
			t.Fatalf("unexpectedly accepted invalid identity %q", invalid)
		}
	}
}

func TestNetworkWarpMemoryPersistsAcrossDaemonRestart(t *testing.T) {
	dir := t.TempDir()
	identity := strings.Repeat("c", 64)

	first := &Daemon{paths: DataPaths{Dir: dir}, networkIdentity: identity}
	first.rememberCurrentNetworkNeedsWarp()

	restarted := &Daemon{paths: DataPaths{Dir: dir}, networkIdentity: identity}
	if !restarted.networkNeedsWarp() {
		t.Fatal("expected WARP preference to survive a daemon restart")
	}

	restarted.networkIdentityMu.Lock()
	restarted.networkIdentity = strings.Repeat("d", 64)
	restarted.networkIdentityMu.Unlock()
	if restarted.networkNeedsWarp() {
		t.Fatal("persisted WARP preference must not apply to a different network")
	}
}

func TestRememberedWarpMethodIsScopedToNetwork(t *testing.T) {
	dir := t.TempDir()
	firstID := strings.Repeat("a", 64)
	secondID := strings.Repeat("b", 64)
	first := &Daemon{paths: DataPaths{Dir: dir}, networkIdentity: firstID}
	second := &Daemon{paths: DataPaths{Dir: dir}, networkIdentity: secondID}

	first.rememberCurrentNetworkWarpWay("fragment")
	if got := first.rememberedCurrentNetworkWarpWay(); got != "fragment" {
		t.Fatalf("first network remembered method = %q, want fragment", got)
	}
	if got := second.rememberedCurrentNetworkWarpWay(); got != "" {
		t.Fatalf("second network inherited another network's method %q", got)
	}
	second.rememberCurrentNetworkWarpWay("sni")
	if got := first.rememberedCurrentNetworkWarpWay(); got != "fragment" {
		t.Fatalf("first network method changed to %q", got)
	}
	if got := second.rememberedCurrentNetworkWarpWay(); got != "sni" {
		t.Fatalf("second network remembered method = %q, want sni", got)
	}
}

func TestRememberedWarpMethodPreservesLegacyMemoryAndRejectsInvalid(t *testing.T) {
	dir := t.TempDir()
	identity := strings.Repeat("c", 64)
	d := &Daemon{paths: DataPaths{Dir: dir}, networkIdentity: identity}
	d.rememberCurrentNetworkNeedsWarp()

	if got := d.rememberedCurrentNetworkWarpWay(); got != "" {
		t.Fatalf("unexpected method before one succeeds: %q", got)
	}
	d.rememberCurrentNetworkWarpWay("not-a-method")
	if got := d.rememberedCurrentNetworkWarpWay(); got != "" {
		t.Fatalf("invalid method was persisted as %q", got)
	}
	d.rememberCurrentNetworkWarpWay("plain")
	if got := d.rememberedCurrentNetworkWarpWay(); got != "" {
		t.Fatalf("remembered plain method = %q, want automatic order", got)
	}
	if got := d.readNetworkWarpMemory().Methods[identity].Way; got != "plain" {
		t.Fatalf("plain method history was lost: %q", got)
	}
	if !d.networkNeedsWarp() {
		t.Fatal("saving method removed the existing WARP network preference")
	}
}

func TestRememberedGatewaysAreScopedAndBounded(t *testing.T) {
	dir := t.TempDir()
	identity := strings.Repeat("e", 64)
	other := strings.Repeat("f", 64)
	d := &Daemon{paths: DataPaths{Dir: dir}, networkIdentity: identity}
	d.rememberCurrentNetworkWarpSession("fragment", warp.Info{Gateway: "162.159.192.2:2408"}, true)
	d.rememberCurrentNetworkWarpSession("sni", warp.Info{Gateway: "162.159.192.3:2408"}, true)
	got := d.rememberedCurrentNetworkWarpGateways()
	if len(got) != 2 || got[0] != "162.159.192.3:2408" || got[1] != "162.159.192.2:2408" {
		t.Fatalf("remembered gateways = %#v", got)
	}
	d.networkIdentity = other
	if got := d.rememberedCurrentNetworkWarpGateways(); len(got) != 0 {
		t.Fatalf("gateways leaked to another network: %#v", got)
	}
	d.networkIdentity = identity
	for i := 10; i < 40; i++ {
		d.rememberCurrentNetworkWarpSession("plain", warp.Info{Gateway: fmt.Sprintf("162.159.192.%d:2408", i)}, false)
	}

	// Keep up to 24 successful gateways in private history, but hand only
	// the newest 8 to Aether for its next startup.
	memory := d.readNetworkWarpMemory()
	if got := len(memory.Gateways[identity]); got != maxRememberedGateways {
		t.Fatalf("stored gateway history length = %d, want %d", got, maxRememberedGateways)
	}
	if got := d.rememberedCurrentNetworkWarpGateways(); len(got) != 8 {
		t.Fatalf("gateways handed to Aether = %d, want 8", len(got))
	}
}

func TestExplicitWayDoesNotReplaceRememberedAutomaticMethod(t *testing.T) {
	d := &Daemon{paths: DataPaths{Dir: t.TempDir()}, networkIdentity: strings.Repeat("a", 64)}
	d.rememberCurrentNetworkWarpSession("fragment", warp.Info{Gateway: "162.159.192.2:2408"}, true)
	d.rememberCurrentNetworkWarpSession("plain", warp.Info{Gateway: "162.159.192.3:2408"}, false)
	if got := d.rememberedCurrentNetworkWarpWay(); got != "fragment" {
		t.Fatalf("explicit method replaced automatic preference: %q", got)
	}
}

func TestNetworkWarpNeedExpiresAfterTwentyFourHours(t *testing.T) {
	dir := t.TempDir()
	identity := strings.Repeat("9", 64)
	d := &Daemon{paths: DataPaths{Dir: dir}, networkIdentity: identity}

	memory := d.readNetworkWarpMemory()
	memory.Networks[identity] = time.Now().UTC().Add(-23 * time.Hour)
	d.writeNetworkWarpMemory(memory)
	if !d.networkNeedsWarp() {
		t.Fatal("a recent WARP fallback record should still be remembered")
	}

	memory.Networks[identity] = time.Now().UTC().Add(-25 * time.Hour)
	d.writeNetworkWarpMemory(memory)
	if d.networkNeedsWarp() {
		t.Fatal("an expired WARP fallback record must return to Direct-first")
	}
}

func TestSuccessfulWarpPrewarmDoesNotMarkNetworkAsNeedingWarp(t *testing.T) {
	d := &Daemon{paths: DataPaths{Dir: t.TempDir()}, networkIdentity: strings.Repeat("7", 64)}
	d.rememberCurrentNetworkWarpSession("fragment", warp.Info{Gateway: "162.159.192.2:2408"}, true)
	if d.networkNeedsWarp() {
		t.Fatal("a successful WARP prewarm must not imply Direct failed")
	}
	if got := d.rememberedCurrentNetworkWarpWay(); got != "fragment" {
		t.Fatalf("prewarmed method history was not retained: %q", got)
	}
	if got := len(d.rememberedCurrentNetworkWarpGateways()); got != 1 {
		t.Fatalf("prewarmed gateway history was not retained: %d", got)
	}
}

func TestDirectRecoveryClearsOnlyWARPNeedPreference(t *testing.T) {
	d := &Daemon{paths: DataPaths{Dir: t.TempDir()}, networkIdentity: strings.Repeat("8", 64)}
	d.rememberCurrentNetworkNeedsWarp()
	d.rememberCurrentNetworkWarpSession("plain", warp.Info{Gateway: "162.159.192.3:2408"}, true)
	if !d.networkNeedsWarp() {
		t.Fatal("expected WARP need to be recorded")
	}
	d.forgetCurrentNetworkNeedsWarp()
	if d.networkNeedsWarp() {
		t.Fatal("Direct recovery did not clear the WARP need preference")
	}
	if got := d.rememberedCurrentNetworkWarpWay(); got != "" {
		t.Fatalf("Direct recovery should retain plain history but use automatic order: %q", got)
	}
	if got := d.readNetworkWarpMemory().Methods[d.currentNetworkIdentity()].Way; got != "plain" {
		t.Fatalf("Direct recovery erased the method history: %q", got)
	}
	if got := len(d.rememberedCurrentNetworkWarpGateways()); got != 1 {
		t.Fatalf("Direct recovery erased gateway history: %d", got)
	}
}

func TestRememberedOperatorSNIIsHashedScopedAndExpires(t *testing.T) {
	dir := t.TempDir()
	key := strings.Repeat("e", 64)
	d := &Daemon{paths: DataPaths{Dir: dir}}
	d.rememberOperatorSNI(key, "nodejs.org")
	if got := d.rememberedOperatorSNI(key); got != "nodejs.org" { t.Fatalf("remembered SNI = %q", got) }
	if got := d.rememberedOperatorSNI(strings.Repeat("f", 64)); got != "" { t.Fatalf("SNI leaked across operators: %q", got) }
	memory := d.readNetworkWarpMemory()
	entry := memory.OperatorSNIs[key]
	entry.UpdatedAt = time.Now().Add(-rememberedOperatorSNIAge - time.Hour)
	memory.OperatorSNIs[key] = entry
	d.writeNetworkWarpMemory(memory)
	if got := d.rememberedOperatorSNI(key); got != "" { t.Fatalf("expired SNI = %q, want empty", got) }
}
func TestRememberOperatorSNIDropsInvalidNames(t *testing.T) {
	d := &Daemon{paths: DataPaths{Dir: t.TempDir()}}
	d.rememberOperatorSNI(strings.Repeat("a", 64), "https://bad.example/path")
	if got := d.rememberedOperatorSNI(strings.Repeat("a", 64)); got != "" { t.Fatalf("invalid SNI persisted: %q", got) }
}
func TestOperatorKeyFromASNIsOpaqueAndStable(t *testing.T) {
	first := operatorKeyFromASN("12345")
	if len(first) != 64 || first == "12345" || first != operatorKeyFromASN("12345") { t.Fatalf("unexpected operator digest %q", first) }
	if first == operatorKeyFromASN("54321") { t.Fatal("different ASNs produced the same operator digest") }
}


func TestRememberedGatewayDroppedAfterThreeConfirmedMisses(t *testing.T) {
	d := &Daemon{paths: DataPaths{Dir: t.TempDir()}, networkIdentity: strings.Repeat("a", 64)}
	gateway := "162.159.192.2:2408"
	other := "162.159.192.3:2408"
	d.rememberCurrentNetworkWarpSession("sni", warp.Info{Gateway: gateway}, true)
	d.rememberCurrentNetworkWarpSession("sni", warp.Info{Gateway: other}, true)

	for i := 0; i < rememberedGatewayMissLimit-1; i++ {
		d.recordCurrentNetworkWarpGatewayCheck([]string{other}, []string{gateway})
		got := d.rememberedCurrentNetworkWarpGateways()
		if len(got) != 2 {
			t.Fatalf("gateway dropped before %d confirmed misses: %#v", rememberedGatewayMissLimit, got)
		}
	}
	// A check where none answered is inconclusive and must not add a strike.
	d.recordCurrentNetworkWarpGatewayCheck(nil, []string{gateway, other})
	if got := len(d.rememberedCurrentNetworkWarpGateways()); got != 2 {
		t.Fatalf("all-silent preflight changed history: %d", got)
	}
	d.recordCurrentNetworkWarpGatewayCheck([]string{other}, []string{gateway})
	got := d.rememberedCurrentNetworkWarpGateways()
	if len(got) != 1 || got[0] != other {
		t.Fatalf("gateway with three confirmed misses was not dropped: %#v", got)
	}
}

func TestRememberedGatewaySuccessResetsMissCount(t *testing.T) {
	d := &Daemon{paths: DataPaths{Dir: t.TempDir()}, networkIdentity: strings.Repeat("b", 64)}
	gateway := "162.159.192.4:2408"
	other := "162.159.192.5:2408"
	d.rememberCurrentNetworkWarpSession("sni", warp.Info{Gateway: gateway}, true)
	d.rememberCurrentNetworkWarpSession("sni", warp.Info{Gateway: other}, true)
	d.recordCurrentNetworkWarpGatewayCheck([]string{other}, []string{gateway})
	d.recordCurrentNetworkWarpGatewayCheck([]string{other}, []string{gateway})
	d.recordCurrentNetworkWarpGatewayCheck([]string{gateway, other}, nil)
	d.recordCurrentNetworkWarpGatewayCheck([]string{other}, []string{gateway})
	got := d.rememberedCurrentNetworkWarpGateways()
	if len(got) != 2 {
		t.Fatalf("successful gateway handshake did not reset misses: %#v", got)
	}
}


func TestOperatorWarpMemoryIsSharedAcrossNetworks(t *testing.T) {
	dir := t.TempDir()
	operator := strings.Repeat("a", 64)
	first := &Daemon{paths: DataPaths{Dir: dir}, networkIdentity: strings.Repeat("b", 64)}
	second := &Daemon{paths: DataPaths{Dir: dir}, networkIdentity: strings.Repeat("c", 64)}
	info := warp.Info{Gateway: "162.159.192.22:2408"}
	first.rememberOperatorWarpSession(operator, "fragment", info, true)
	if got := second.rememberedOperatorWarpWay(operator); got != "fragment" {
		t.Fatalf("same-operator network did not inherit method: %q", got)
	}
	if got := second.rememberedOperatorWarpGateways(operator); len(got) != 1 || got[0] != info.Gateway {
		t.Fatalf("same-operator network did not inherit gateway: %#v", got)
	}
	if got := second.rememberedOperatorWarpWay(strings.Repeat("d", 64)); got != "" {
		t.Fatalf("different operator inherited method: %q", got)
	}
}

func TestOperatorGatewayMissesRequireConfirmedAlternative(t *testing.T) {
	d := &Daemon{paths: DataPaths{Dir: t.TempDir()}}
	operator := strings.Repeat("e", 64)
	gateway := "162.159.192.31:2408"
	other := "162.159.192.32:2408"
	d.rememberOperatorWarpSession(operator, "sni", warp.Info{Gateway: gateway}, true)
	d.rememberOperatorWarpSession(operator, "sni", warp.Info{Gateway: other}, true)
	d.recordOperatorWarpGatewayCheck(operator, nil, []string{gateway, other})
	if got := len(d.rememberedOperatorWarpGateways(operator)); got != 2 {
		t.Fatalf("inconclusive check changed operator gateways: %d", got)
	}
	for i := 0; i < rememberedGatewayMissLimit; i++ {
		d.recordOperatorWarpGatewayCheck(operator, []string{other}, []string{gateway})
	}
	got := d.rememberedOperatorWarpGateways(operator)
	if len(got) != 1 || got[0] != other {
		t.Fatalf("three confirmed misses did not prune operator gateway: %#v", got)
	}
}

func TestOperatorExplicitWayDoesNotReplaceAutomaticMethod(t *testing.T) {
	d := &Daemon{paths: DataPaths{Dir: t.TempDir()}}
	operator := strings.Repeat("f", 64)
	d.rememberOperatorWarpSession(operator, "fragment", warp.Info{Gateway: "162.159.192.41:2408"}, true)
	d.rememberOperatorWarpSession(operator, "plain", warp.Info{Gateway: "162.159.192.42:2408"}, false)
	if got := d.rememberedOperatorWarpWay(operator); got != "fragment" {
		t.Fatalf("explicit way overwrote automatic operator method: %q", got)
	}
	if got := len(d.rememberedOperatorWarpGateways(operator)); got != 2 {
		t.Fatalf("explicit way gateway was not remembered: %d", got)
	}
}


func TestRememberedGatewayProfileIsScopedToNetwork(t *testing.T) {
	dir := t.TempDir()
	firstID, secondID := strings.Repeat("1", 64), strings.Repeat("2", 64)
	first := &Daemon{paths: DataPaths{Dir: dir}, networkIdentity: firstID}
	second := &Daemon{paths: DataPaths{Dir: dir}, networkIdentity: secondID}
	first.rememberCurrentNetworkWarpSession("sni", warp.Info{
		Gateway: "162.159.192.55:2408", Profile: "profile-a", Carrier: "carrier-a",
	}, true)
	profile, carrier := first.rememberedCurrentNetworkWarpGatewayProfile()
	if profile != "profile-a" || carrier != "carrier-a" {
		t.Fatalf("current network metadata profile=%q carrier=%q", profile, carrier)
	}
	if profile, carrier = second.rememberedCurrentNetworkWarpGatewayProfile(); profile != "" || carrier != "" {
		t.Fatalf("gateway metadata leaked to another network: profile=%q carrier=%q", profile, carrier)
	}
}

func TestRememberedGatewayProfileIsSharedByOperator(t *testing.T) {
	dir := t.TempDir()
	operator := strings.Repeat("3", 64)
	first := &Daemon{paths: DataPaths{Dir: dir}, networkIdentity: strings.Repeat("4", 64)}
	second := &Daemon{paths: DataPaths{Dir: dir}, networkIdentity: strings.Repeat("5", 64)}
	first.rememberOperatorWarpSession(operator, "fragment", warp.Info{
		Gateway: "162.159.192.56:2408", Profile: "profile-b", Carrier: "carrier-b",
	}, true)
	profile, carrier := second.rememberedOperatorWarpGatewayProfile(operator)
	if profile != "profile-b" || carrier != "carrier-b" {
		t.Fatalf("operator metadata profile=%q carrier=%q", profile, carrier)
	}
	if profile, carrier = second.rememberedOperatorWarpGatewayProfile(strings.Repeat("6", 64)); profile != "" || carrier != "" {
		t.Fatalf("gateway metadata leaked to another operator: profile=%q carrier=%q", profile, carrier)
	}
}


func TestOperatorWarpNeedIsSharedAcrossNetworksAndExpires(t *testing.T) {
	dir := t.TempDir()
	operator := operatorKeyFromASN("12345")
	first := &Daemon{paths: DataPaths{Dir: dir}, networkIdentity: strings.Repeat("a", 64)}
	second := &Daemon{paths: DataPaths{Dir: dir}, networkIdentity: strings.Repeat("b", 64)}
	otherOperator := operatorKeyFromASN("54321")

	first.rememberOperatorNeedsWarp(operator)
	if !second.operatorNeedsWarp(operator) {
		t.Fatal("same operator on a different network did not inherit WARP preference")
	}
	if second.operatorNeedsWarp(otherOperator) {
		t.Fatal("different operator inherited WARP preference")
	}

	memory := second.readNetworkWarpMemory()
	entry := memory.OperatorNeeds[operator]
	entry.UpdatedAt = time.Now().UTC().Add(-rememberedWarpNeedAge - time.Minute)
	memory.OperatorNeeds[operator] = entry
	second.writeNetworkWarpMemory(memory)
	if second.operatorNeedsWarp(operator) {
		t.Fatal("operator WARP preference did not expire after 24 hours")
	}

	first.rememberOperatorNeedsWarp(operator)
	second.forgetOperatorNeedsWarp(operator)
	if first.operatorNeedsWarp(operator) {
		t.Fatal("successful Direct recovery did not clear operator WARP preference")
	}
}

func TestOperatorWarpNeedRequiresValidOpaqueKey(t *testing.T) {
	d := &Daemon{paths: DataPaths{Dir: t.TempDir()}}
	d.rememberOperatorNeedsWarp("AS12345")
	if d.operatorNeedsWarp("AS12345") {
		t.Fatal("raw ASN was accepted as a persisted operator key")
	}
}


func TestEngineWarpNeedIsRememberedForNetworkAndOperator(t *testing.T) {
	d := &Daemon{
		paths: DataPaths{Dir: t.TempDir()},
		networkIdentity: strings.Repeat("1", 64),
	}
	operator := operatorKeyFromASN("12345")
	e := &proxyEngine{warpOperatorKey: operator}

	d.rememberEngineNeedsWarp(e)
	if !d.networkNeedsWarp() {
		t.Fatal("engine fallback did not remember the current network")
	}
	if !d.operatorNeedsWarp(operator) {
		t.Fatal("engine fallback did not remember the operator across networks")
	}

	d.forgetEngineNeedsWarp(e)
	if d.networkNeedsWarp() {
		t.Fatal("Direct recovery did not clear the current network preference")
	}
	if d.operatorNeedsWarp(operator) {
		t.Fatal("Direct recovery did not clear the operator preference")
	}
}

func TestMergePreferredWarpGatewaysIncludesOperatorHistory(t *testing.T) {
	current := []string{
		"162.159.192.1:443",
		"162.159.192.2:443",
		"162.159.192.3:443",
		"162.159.192.4:443",
		"162.159.192.5:443",
		"162.159.192.6:443",
	}
	operator := []string{
		"162.159.192.5:443", // duplicate of current-network history
		"162.159.192.7:443",
		"162.159.192.8:443",
		"162.159.192.9:443",
		"162.159.192.10:443",
	}

	got := mergePreferredWarpGateways(current, operator)
	want := []string{
		"162.159.192.1:443",
		"162.159.192.2:443",
		"162.159.192.3:443",
		"162.159.192.4:443",
		"162.159.192.5:443",
		"162.159.192.7:443",
		"162.159.192.8:443",
		"162.159.192.9:443",
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("merged gateways = %#v, want %#v", got, want)
	}
}

func TestMergePreferredWarpGatewaysFillsUnusedSlotsFromCurrentNetwork(t *testing.T) {
	current := []string{
		"162.159.192.1:443",
		"162.159.192.2:443",
		"162.159.192.3:443",
		"162.159.192.4:443",
		"162.159.192.5:443",
	}
	operator := []string{"162.159.192.7:443"}

	got := mergePreferredWarpGateways(current, operator)
	want := []string{
		"162.159.192.1:443",
		"162.159.192.2:443",
		"162.159.192.3:443",
		"162.159.192.4:443",
		"162.159.192.7:443",
		"162.159.192.5:443",
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("merged gateways = %#v, want %#v", got, want)
	}
}

func TestMergePreferredWarpGatewaysRejectsInvalidAndBoundsResults(t *testing.T) {
	current := []string{"not-an-endpoint", "162.159.192.1:443"}
	operator := make([]string, 0, 12)
	for i := 2; i <= 12; i++ {
		operator = append(operator, fmt.Sprintf("162.159.192.%d:443", i))
	}
	got := mergePreferredWarpGateways(current, operator)
	if len(got) != 8 {
		t.Fatalf("merged gateway count = %d, want 8: %#v", len(got), got)
	}
	for _, address := range got {
		if !validRememberedGateway(address) {
			t.Fatalf("invalid gateway reached Aether: %q", address)
		}
	}
}


func TestDirectPreferenceIsRememberedPerNetworkAndOperator(t *testing.T) {
	dir := t.TempDir()
	operator := strings.Repeat("a", 64)
	firstID, secondID := strings.Repeat("b", 64), strings.Repeat("c", 64)
	first := &Daemon{paths: DataPaths{Dir: dir}, networkIdentity: firstID}
	second := &Daemon{paths: DataPaths{Dir: dir}, networkIdentity: secondID}

	first.rememberDirectRoute(operator)
	if !first.networkPrefersDirect() || !first.operatorPrefersDirect(operator) {
		t.Fatal("successful Direct route was not remembered")
	}
	if second.networkPrefersDirect() {
		t.Fatal("network-specific Direct preference leaked to another network")
	}
	if !second.operatorPrefersDirect(operator) {
		t.Fatal("same operator did not inherit its proven Direct preference")
	}
	if second.operatorPrefersDirect(strings.Repeat("d", 64)) {
		t.Fatal("Direct preference leaked to another operator")
	}
}

func TestWARPPreferenceReplacesDirectPreference(t *testing.T) {
	dir := t.TempDir()
	identity, operator := strings.Repeat("e", 64), strings.Repeat("f", 64)
	d := &Daemon{paths: DataPaths{Dir: dir}, networkIdentity: identity}
	d.rememberDirectRoute(operator)
	if !d.networkPrefersDirect() || !d.operatorPrefersDirect(operator) {
		t.Fatal("expected Direct preference before WARP fallback")
	}
	d.rememberEngineNeedsWarp(&proxyEngine{warpOperatorKey: operator})
	if d.networkPrefersDirect() || d.operatorPrefersDirect(operator) {
		t.Fatal("successful WARP fallback did not clear Direct preference")
	}
	if !d.networkNeedsWarp() || !d.operatorNeedsWarp(operator) {
		t.Fatal("successful WARP fallback was not remembered")
	}
}

func TestDirectRecoveryReplacesWARPPreference(t *testing.T) {
	dir := t.TempDir()
	identity, operator := strings.Repeat("1", 64), strings.Repeat("2", 64)
	d := &Daemon{paths: DataPaths{Dir: dir}, networkIdentity: identity}
	d.rememberEngineNeedsWarp(&proxyEngine{warpOperatorKey: operator})
	d.forgetEngineNeedsWarp(&proxyEngine{warpOperatorKey: operator})
	if d.networkNeedsWarp() || d.operatorNeedsWarp(operator) {
		t.Fatal("Direct recovery did not clear WARP-first preference")
	}
	if !d.networkPrefersDirect() || !d.operatorPrefersDirect(operator) {
		t.Fatal("Direct recovery was not remembered")
	}
}

func TestDirectPreferenceExpiresAfterTwentyFourHours(t *testing.T) {
	dir := t.TempDir()
	identity, operator := strings.Repeat("3", 64), strings.Repeat("4", 64)
	d := &Daemon{paths: DataPaths{Dir: dir}, networkIdentity: identity}
	d.rememberDirectRoute(operator)
	memory := d.readNetworkWarpMemory()
	memory.DirectNetworks[identity] = time.Now().Add(-rememberedWarpNeedAge - time.Minute)
	memory.OperatorDirect[operator] = time.Now().Add(-rememberedWarpNeedAge - time.Minute)
	d.writeNetworkWarpMemory(memory)
	if d.networkPrefersDirect() || d.operatorPrefersDirect(operator) {
		t.Fatal("expired Direct preference was still applied")
	}
}


func TestRememberedWarpRoutePrecedence(t *testing.T) {
	tests := []struct {
		name string
		networkNeedsWarp bool
		networkPrefersDirect bool
		operatorNeedsWarp bool
		operatorPrefersDirect bool
		want bool
	}{
		{name: "network WARP requirement wins", networkNeedsWarp: true, operatorPrefersDirect: true, want: true},
		{name: "network Direct success beats operator WARP history", networkPrefersDirect: true, operatorNeedsWarp: true, want: false},
		{name: "operator Direct success clears older operator WARP history", operatorNeedsWarp: true, operatorPrefersDirect: true, want: false},
		{name: "operator WARP history applies without Direct recovery", operatorNeedsWarp: true, want: true},
		{name: "no remembered route stays Direct first"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := rememberedWarpPreferred(tt.networkNeedsWarp, tt.networkPrefersDirect, tt.operatorNeedsWarp, tt.operatorPrefersDirect)
			if got != tt.want {
				t.Fatalf("rememberedWarpPreferred() = %v, want %v", got, tt.want)
			}
		})
	}
}


func TestRememberedPlainMethodFallsBackToAutomaticOrder(t *testing.T) {
	dir := t.TempDir()
	networkID := strings.Repeat("a", 64)
	operatorID := strings.Repeat("b", 64)
	d := &Daemon{paths: DataPaths{Dir: dir}, networkIdentity: networkID}

	d.rememberCurrentNetworkWarpWay("plain")
	if got := d.rememberedCurrentNetworkWarpWay(); got != "" {
		t.Fatalf("remembered plain network method = %q, want automatic order", got)
	}
	d.rememberOperatorWarpSession(operatorID, "plain", warp.Info{}, true)
	if got := d.rememberedOperatorWarpWay(operatorID); got != "" {
		t.Fatalf("remembered plain operator method = %q, want automatic order", got)
	}
}
