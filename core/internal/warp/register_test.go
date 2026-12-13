package warp

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestHasIdentity(t *testing.T) {
	dir := t.TempDir()
	if HasIdentity(dir) {
		t.Fatal("empty directory unexpectedly has an identity")
	}
	if err := os.WriteFile(filepath.Join(dir, identityFile), []byte("identity"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !HasIdentity(dir) {
		t.Fatal("saved identity was not detected")
	}
}

func TestRegisterUsesTheLocalUpstreamAndSavesIdentity(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fixture is a POSIX executable")
	}
	root := t.TempDir()
	binary := filepath.Join(root, "aether")
	script := "#!/bin/sh\n[ \"$AETHER_UPSTREAM\" = \"socks5://127.0.0.1:1234\" ] || exit 7\nprintf identity > aether-masque.toml\n"
	if err := os.WriteFile(binary, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "warp")
	if err := Register(context.Background(), binary, dir, "socks5://127.0.0.1:1234"); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if !HasIdentity(dir) {
		t.Fatal("registration did not leave an identity")
	}
}
