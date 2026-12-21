package service

import (
	"os"
	"path/filepath"
	"testing"
)

func TestAetherBinaryBesideCore(t *testing.T) {
	dir := t.TempDir()
	core := filepath.Join(dir, "vista-vpn-core")
	if err := os.WriteFile(core, []byte("core"), 0o600); err != nil {
		t.Fatal(err)
	}
	linux := filepath.Join(dir, "aether")
	if err := os.WriteFile(linux, []byte("engine"), 0o700); err != nil {
		t.Fatal(err)
	}
	if got := aetherBinaryBeside(core, "linux"); got != linux {
		t.Fatalf("linux engine path = %q, want %q", got, linux)
	}
	windows := filepath.Join(dir, "aether.exe")
	if err := os.WriteFile(windows, []byte("engine"), 0o700); err != nil {
		t.Fatal(err)
	}
	if got := aetherBinaryBeside(core, "windows"); got != windows {
		t.Fatalf("Windows engine path = %q, want %q", got, windows)
	}
	if got := aetherBinaryBeside(core, "android"); got != "" {
		t.Fatalf("Android engine path = %q, want empty", got)
	}
	if got := aetherBinaryBeside(filepath.Join(dir, "missing-core"), "linux"); got != linux {
		t.Fatalf("lookup should depend on sidecar, got %q, want %q", got, linux)
	}
	if got := aetherBinaryBeside("", "linux"); got != "" {
		t.Fatalf("empty executable path = %q, want empty", got)
	}
}

func TestAetherBinaryBesideCoreMissing(t *testing.T) {
	dir := t.TempDir()
	core := filepath.Join(dir, "vista-vpn-core")
	if err := os.WriteFile(core, []byte("core"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := aetherBinaryBeside(core, "linux"); got != "" {
		t.Fatalf("missing engine path = %q, want empty", got)
	}
}
