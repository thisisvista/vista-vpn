//go:build windows || linux

package portowner

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestListener(t *testing.T) {
	self, err := os.Executable()
	if err != nil { t.Fatal(err) }
	for _, network := range []string{"tcp4", "tcp6"} {
		addr := "127.0.0.1:0"
		if network == "tcp6" { addr = "[::1]:0" }
		ln, err := net.Listen(network, addr)
		if err != nil { t.Logf("%s: %v", network, err); continue }
		port := uint16(ln.Addr().(*net.TCPAddr).Port)
		got, err := Listener(port)
		if err != nil { ln.Close(); t.Fatalf("%s: %v", network, err) }
		if !strings.EqualFold(filepath.Base(got), filepath.Base(self)) {
			ln.Close()
			t.Fatalf("%s: %q, want %q", network, got, self)
		}
		ln.Close()
		if _, err := Listener(port); !errors.Is(err, ErrNotFound) {
			t.Fatalf("%s closed: %v", network, err)
		}
	}
}
