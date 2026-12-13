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


func TestRegisterWithFallbackUsesDirectWhenAvailable(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fixture is a POSIX executable")
	}
	root := t.TempDir()
	binary := filepath.Join(root, "aether")
	script := "#!/bin/sh\n[ -z \"$AETHER_UPSTREAM\" ] || exit 7\nprintf identity > aether-masque.toml\n"
	if err := os.WriteFile(binary, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	route, err := RegisterWithFallback(context.Background(), binary, filepath.Join(root, "warp"), "socks5://127.0.0.1:1234")
	if err != nil {
		t.Fatalf("RegisterWithFallback: %v", err)
	}
	if route != "directly" {
		t.Fatalf("route = %q, want directly", route)
	}
}

func TestRegisterWithFallbackRetriesThroughLocalProxy(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fixture is a POSIX executable")
	}
	root := t.TempDir()
	binary := filepath.Join(root, "aether")
	marker := filepath.Join(root, "first-attempt")
	script := "#!/bin/sh\nif [ -z \"$AETHER_UPSTREAM\" ]; then touch \""+marker+"\"; exit 8; fi\ntest -f \""+marker+"\" || exit 9\nprintf identity > aether-masque.toml\n"
	if err := os.WriteFile(binary, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	route, err := RegisterWithFallback(context.Background(), binary, filepath.Join(root, "warp"), "socks5://127.0.0.1:1234")
	if err != nil {
		t.Fatalf("RegisterWithFallback: %v", err)
	}
	if route != "through Vista proxy" {
		t.Fatalf("route = %q, want through Vista proxy", route)
	}
}
