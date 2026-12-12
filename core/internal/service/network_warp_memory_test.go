package service

import (
	"strings"
	"testing"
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
	if got := d.rememberedCurrentNetworkWarpWay(); got != "plain" {
		t.Fatalf("remembered method = %q, want plain", got)
	}
	if !d.networkNeedsWarp() {
		t.Fatal("saving method removed the existing WARP network preference")
	}
}
