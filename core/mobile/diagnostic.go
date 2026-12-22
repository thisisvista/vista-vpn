package mobile

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/thisisvista/vista-vpn/core/internal/logx"
)

// diagnostic is set ("1") only in a diagnostic Android build. Ordinary
// releases keep logs in memory; diagnostic builds persist them for crash
// investigation and show the tail of a run that ended without Stop.
var diagnostic string

// Diagnostic reports whether this is a diagnostic build for the Android host.
func Diagnostic() bool { return diagnostic == "1" }

const (
	runningMarker = "core-running"
	previousLines = 150
)

var logFileOn bool

// startDiagnostics enables persistent logs and marks this run as active.
func startDiagnostics(dir, logDir string) []string {
	if !Diagnostic() {
		return nil
	}
	marker := filepath.Join(dir, runningMarker)
	var lines []string
	if _, err := os.Stat(marker); err == nil {
		lines = lastRunLines(logDir, previousLines)
	}
	if !logFileOn {
		logFileOn = logx.EnableFile(logDir, false)
	}
	_ = os.WriteFile(marker, []byte("1"), 0o600)
	return lines
}

func logDiagnostics(lines []string) {
	if !Diagnostic() {
		return
	}
	logx.Info("diagnostic build: the log is kept in files; an unclean previous run is shown at startup")
	if len(lines) == 0 {
		return
	}
	logx.Warn("the last run ended without stopping; its last %d lines follow", len(lines))
	for _, line := range lines {
		logx.Warn("last run| %s", line)
	}
}

func stopDiagnostics(dir string) {
	if Diagnostic() {
		_ = os.Remove(filepath.Join(dir, runningMarker))
	}
}

// lastRunLines returns up to n lines from the newest daily log, beginning at
// the last service-start marker. Reads only a bounded tail of the file.
func lastRunLines(logDir string, n int) []string {
	entries, err := os.ReadDir(logDir)
	if err != nil {
		return nil
	}
	var names []string
	for _, entry := range entries {
		if entry.Type().IsRegular() && strings.HasSuffix(entry.Name(), ".log") {
			names = append(names, entry.Name())
		}
	}
	if len(names) == 0 {
		return nil
	}
	sort.Strings(names)
	file, err := os.Open(filepath.Join(logDir, names[len(names)-1]))
	if err != nil {
		return nil
	}
	defer file.Close()
	const tail = 128 << 10
	if info, err := file.Stat(); err == nil && info.Size() > tail {
		_, _ = file.Seek(info.Size()-tail, io.SeekStart)
	}
	data, _ := io.ReadAll(file)
	if i := bytes.LastIndex(data, []byte("service starting ")); i >= 0 {
		if j := bytes.LastIndexByte(data[:i], '\n'); j >= 0 {
			data = data[j+1:]
		} else {
			data = data[i:]
		}
	}
	lines := strings.Split(strings.TrimRight(string(data), "\r\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	for i := range lines {
		lines[i] = strings.TrimRight(lines[i], "\r")
	}
	return lines
}
