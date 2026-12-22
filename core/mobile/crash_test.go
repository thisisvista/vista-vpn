package mobile

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCatchCrashesReadsAndRemovesPreviousReports(t *testing.T) {
	oldOutput, oldLoaded := crashOutput, crashReportsLoaded
	crashOutput, crashReportsLoaded = os.Stderr, false // Do not redirect this test process's fatal output.
	t.Cleanup(func() { crashOutput, crashReportsLoaded = oldOutput, oldLoaded })

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, crashGo), []byte("panic: previous Go crash\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, crashApp), []byte("uncaught Java exception\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	got := catchCrashes(dir)
	if got[crashGo] != "panic: previous Go crash\n" || got[crashApp] != "uncaught Java exception\n" || len(got) != 2 {
		t.Fatalf("unexpected reports: %#v", got)
	}
	if again := catchCrashes(dir); len(again) != 0 {
		t.Fatalf("reports were read more than once: %#v", again)
	}
	if err := os.WriteFile(filepath.Join(dir, androidLog), []byte("Android error after core restart\\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := catchCrashes(dir); got[androidLog] != "Android error after core restart\\n" || len(got) != 1 {
		t.Fatalf("fresh Android diagnostic log was not consumed on restart: %#v", got)
	}
}
