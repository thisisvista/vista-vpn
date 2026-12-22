package mobile

import (
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"

	"github.com/thisisvista/vista-vpn/core/internal/logx"
)

const (
	crashGo   = "crash-go.txt"
	crashApp  = "crash-app.txt"
	androidLog = "android-log.txt"
	crashLines = 300
)

var (
	crashOutput        *os.File
	crashReportsLoaded bool
	reportFiles         = []string{crashGo, crashApp, androidLog}
)

// catchCrashes reads reports left by an earlier process and captures this
// process's Go fatal output for the next start.
func catchCrashes(dir string) map[string]string {
	reports := make(map[string]string)
	// The Android app can stop and start the core more than once in one
	// process. Never remove crashGo while the runtime still has it open.
	for _, name := range reportFiles {
		// crashGo remains open for the life of the process, so the two crash
		// reports are consumed only on the first core start. Android diagnostic
		// logs are freshly collected before every start and must be consumed
		// every time, including after an in-process core restart.
		if crashReportsLoaded && name != androidLog {
			continue
		}
		path := filepath.Join(dir, name)
		if data, err := os.ReadFile(path); err == nil && len(strings.TrimSpace(string(data))) > 0 {
			reports[name] = string(data)
		}
		_ = os.Remove(path)
	}
	crashReportsLoaded = true
	if crashOutput == nil {
		f, err := os.OpenFile(filepath.Join(dir, crashGo), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err == nil && debug.SetCrashOutput(f, debug.CrashOptions{}) == nil {
			crashOutput = f
		} else if f != nil {
			_ = f.Close()
		}
	}
	return reports
}

// logCrashes adds the previous process's reports to the ordinary core log.
func logCrashes(reports map[string]string) {
	for _, name := range reportFiles {
		report, ok := reports[name]
		if !ok {
			continue
		}
		lines := strings.Split(strings.TrimSpace(report), "\n")
		if len(lines) > crashLines {
			lines = append(lines[:crashLines], "[... cut]")
		}
		prefix := "crash| "
		if name == androidLog {
			logx.Warn("Android recent error log follows lines=%d", len(lines))
			prefix = "android| "
		} else {
			logx.Warn("the previous app process left a crash report file=%s lines=%d", name, len(lines))
		}
		for _, line := range lines {
			logx.Warn("%s%s", prefix, strings.TrimRight(line, "\r"))
		}
	}
}
