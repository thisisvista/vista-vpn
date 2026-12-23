//go:build linux

package portowner

import (
	"bytes"
	"os"
	"strconv"
	"strings"
)

var procDir = "/proc"

// listener finds the listening socket inode in procfs, then the process
// holding that socket. Linux restricts inspection to processes visible to
// the current user, so failure to inspect another user's process is safe.
func listener(want uint16) (string, error) {
	inodes := map[string]bool{}
	for _, table := range []string{"tcp", "tcp6"} {
		data, err := os.ReadFile(procDir + "/net/" + table)
		if err != nil { continue }
		for i, line := range bytes.Split(data, []byte("\n")) {
			f := strings.Fields(string(line))
			if i == 0 || len(f) < 10 || f[3] != "0A" { continue }
			_, hexPort, ok := strings.Cut(f[1], ":")
			p, err := strconv.ParseUint(hexPort, 16, 16)
			if !ok || err != nil || uint16(p) != want || f[9] == "0" { continue }
			inodes["socket:["+f[9]+"]"] = true
		}
	}
	if len(inodes) == 0 { return "", ErrNotFound }
	entries, err := os.ReadDir(procDir)
	if err != nil { return "", err }
	for _, e := range entries {
		if _, err := strconv.Atoi(e.Name()); err != nil { continue }
		dir := procDir + "/" + e.Name() + "/fd"
		fds, err := os.ReadDir(dir)
		if err != nil { continue }
		for _, fd := range fds {
			if target, err := os.Readlink(dir + "/" + fd.Name()); err == nil && inodes[target] {
				return os.Readlink(procDir + "/" + e.Name() + "/exe")
			}
		}
	}
	return "", ErrNotFound
}
