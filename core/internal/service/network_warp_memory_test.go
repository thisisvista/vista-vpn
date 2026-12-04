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
