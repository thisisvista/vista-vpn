package mobile

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLastRunLines(t *testing.T) {
	dir := t.TempDir()
	old := "x INFO  service starting version=old\nx INFO  old line\n"
	if err := os.WriteFile(filepath.Join(dir, "arman-vpn-2026-12-01.log"), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	today := "a INFO  before\r\nb INFO  service starting version=1\r\nc INFO  connecting\r\nd INFO  WARP: starting the engine\r\n"
	if err := os.WriteFile(filepath.Join(dir, "arman-vpn-2026-12-02.log"), []byte(today), 0o600); err != nil {
		t.Fatal(err)
	}
	got := lastRunLines(dir, 10)
	want := []string{"b INFO  service starting version=1", "c INFO  connecting", "d INFO  WARP: starting the engine"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("%q", got)
	}
	if got := lastRunLines(dir, 1); len(got) != 1 || got[0] != want[2] {
		t.Fatalf("the last one: %q", got)
	}
	if got := lastRunLines(filepath.Join(dir, "none"), 5); got != nil {
		t.Fatalf("no folder: %q", got)
	}
}

func TestDiagnosticsMarker(t *testing.T) {
	dir, logDir := t.TempDir(), t.TempDir()
	if lines := startDiagnostics(dir, logDir); lines != nil {
		t.Fatalf("ordinary build: %q", lines)
	}
	if _, err := os.Stat(filepath.Join(dir, runningMarker)); err == nil {
		t.Fatal("ordinary build left the marker")
	}
	diagnostic = "1"
	logFileOn = true
	t.Cleanup(func() { diagnostic, logFileOn = "", false })
	if err := os.WriteFile(filepath.Join(logDir, "arman-vpn-2026-12-02.log"), []byte("x INFO  service starting\ny INFO  last\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if lines := startDiagnostics(dir, logDir); lines != nil {
		t.Fatalf("first start: %q", lines)
	}
	if lines := startDiagnostics(dir, logDir); len(lines) != 2 || lines[1] != "y INFO  last" {
		t.Fatalf("after unclean run: %q", lines)
	}
	stopDiagnostics(dir)
	if lines := startDiagnostics(dir, logDir); lines != nil {
		t.Fatalf("after clean stop: %q", lines)
	}
}
