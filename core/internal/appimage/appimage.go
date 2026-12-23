// Package appimage identifies an AppImage mount and stages files outside it.
// The read-only FUSE mount is inaccessible to root-run helpers and disappears
// when the AppImage exits; the TUN service therefore needs a durable copy.
package appimage

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
)

func Image() (file, mount string, ok bool) {
	if runtime.GOOS != "linux" { return "", "", false }
	file, mount = os.Getenv("APPIMAGE"), os.Getenv("APPDIR")
	if !filepath.IsAbs(file) || !filepath.IsAbs(mount) { return "", "", false }
	exe, err := os.Executable()
	if err != nil || !Inside(exe, mount) { return "", "", false }
	return filepath.Clean(file), filepath.Clean(mount), true
}

func Inside(path, dir string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != "." && filepath.IsLocal(rel)
}

var stageDir = func() (string, error) {
	cache, err := os.UserCacheDir()
	if err != nil { return "", err }
	return filepath.Join(cache, "vista-vpn", "appimage"), nil
}

// Staged returns a usable copy of a helper when it lives inside the AppImage.
func Staged(path string) (string, error) {
	_, mount, ok := Image()
	if !ok || !Inside(path, mount) { return path, nil }
	return stage(path)
}

func stage(path string) (string, error) {
	dir, err := stageDir()
	if err != nil { return "", err }
	if err := os.MkdirAll(dir, 0o755); err != nil { return "", err }
	target := filepath.Join(dir, filepath.Base(path))
	if err := copyTo(path, target, 0o755); err != nil { return "", err }
	if err := copyTo(path+".sig", target+".sig", 0o644); errors.Is(err, fs.ErrNotExist) {
		_ = os.Remove(target + ".sig")
	} else if err != nil { return "", err }
	return target, nil
}

func copyTo(from, to string, mode os.FileMode) error {
	data, err := os.ReadFile(from)
	if err != nil { return err }
	tmp, err := os.CreateTemp(filepath.Dir(to), ".stage-*")
	if err != nil { return err }
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil { _ = tmp.Close(); return err }
	if err := tmp.Chmod(mode); err != nil { _ = tmp.Close(); return err }
	if err := tmp.Close(); err != nil { return err }
	return os.Rename(tmp.Name(), to)
}
