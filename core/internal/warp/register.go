package warp

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/thisisvista/vista-vpn/core/internal/securefile"
)

const identityFile = "aether-masque.toml"

// HasIdentity reports whether the private WARP directory already contains
// the MASQUE identity needed to start a tunnel without registering again.
func HasIdentity(dir string) bool {
	info, err := os.Stat(filepath.Join(dir, identityFile))
	return err == nil && info.Mode().IsRegular() && info.Size() > 0
}

// Register creates the Aether MASQUE identity ahead of time. When upstream
// is set, the registration request travels through Vista's local SOCKS proxy;
// credentials stay in the environment and never appear in argv.
func Register(ctx context.Context, binary, dir, upstream string) error {
	binary = strings.TrimSpace(binary)
	if binary == "" || !filepath.IsAbs(binary) {
		return errors.New("WARP engine binary path must be absolute")
	}
	info, err := os.Stat(binary)
	if err != nil {
		return fmt.Errorf("inspect WARP engine binary: %w", err)
	}
	if !info.Mode().IsRegular() {
		return errors.New("WARP engine binary is not a regular file")
	}
	if err := securefile.EnsurePrivateDir(dir); err != nil {
		return fmt.Errorf("prepare private WARP directory: %w", err)
	}
	if HasIdentity(dir) {
		return nil
	}
	cmd := exec.CommandContext(ctx, binary, "--register", "masque")
	cmd.Dir = dir
	cmd.WaitDelay = 5 * time.Second
	env := withoutEnv(os.Environ(), "AETHER_UPSTREAM")
	if runtime.GOOS == "android" {
		env = append(env, "LD_LIBRARY_PATH="+filepath.Dir(binary))
	}
	if upstream != "" {
		env = append(env, "AETHER_UPSTREAM="+upstream)
	}
	cmd.Env = env
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("Aether MASQUE registration failed: %w", err)
	}
	if !HasIdentity(dir) {
		return errors.New("Aether registration finished without saving a MASQUE identity")
	}
	return nil
}
