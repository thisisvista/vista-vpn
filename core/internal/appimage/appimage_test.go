package appimage

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestInside(t *testing.T) {
	mount := filepath.Join(t.TempDir(), ".mount_abc")
	for path, want := range map[string]bool{
		filepath.Join(mount, "vista-vpn", "core", "vista-vpn-tun"): true,
		mount: false,
		filepath.Join(mount+"x", "file"): false,
		filepath.Join(filepath.Dir(mount), "file"): false,
	} {
		if got := Inside(path, mount); got != want { t.Errorf("Inside(%s) = %t, want %t", path, got, want) }
	}
}

func TestNotFromTheAppImage(t *testing.T) {
	t.Setenv("APPIMAGE", filepath.Join(t.TempDir(), "Vista-VPN.AppImage"))
	t.Setenv("APPDIR", t.TempDir())
	if _, _, ok := Image(); ok { t.Fatal("running from an AppImage") }
	path := filepath.Join(t.TempDir(), "vista-vpn-tun")
	if got, err := Staged(path); err != nil || got != path { t.Fatalf("%s %v", got, err) }
}

func TestStageCopiesTheFileAndItsSignature(t *testing.T) {
	dir := t.TempDir()
	old := stageDir
	stageDir = func() (string, error) { return dir, nil }
	t.Cleanup(func(){ stageDir = old })
	src := filepath.Join(t.TempDir(), "vista-vpn-tun")
	if err := os.WriteFile(src, []byte("tun 1"), 0o644); err != nil { t.Fatal(err) }
	if err := os.WriteFile(src+".sig", []byte("sig 1"), 0o644); err != nil { t.Fatal(err) }
	got, err := stage(src)
	if err != nil { t.Fatal(err) }
	if data, _ := os.ReadFile(got); string(data) != "tun 1" { t.Fatalf("%q", data) }
	if data, _ := os.ReadFile(got+".sig"); string(data) != "sig 1" { t.Fatalf("%q", data) }
	if info, _ := os.Stat(got); runtime.GOOS != "windows" && info.Mode().Perm()&0o111 == 0 { t.Fatalf("mode %v", info.Mode()) }
	if err := os.WriteFile(src, []byte("tun 2"), 0o644); err != nil { t.Fatal(err) }
	if err := os.Remove(src+".sig"); err != nil { t.Fatal(err) }
	if _, err := stage(src); err != nil { t.Fatal(err) }
	if data, _ := os.ReadFile(got); string(data) != "tun 2" { t.Fatalf("%q", data) }
	if _, err := os.Stat(got+".sig"); !os.IsNotExist(err) { t.Fatalf("old signature stayed: %v", err) }
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 { t.Fatalf("left %v", entries) }
}
