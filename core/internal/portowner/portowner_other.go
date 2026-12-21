//go:build !windows && !linux

package portowner

import "errors"

// macOS and other unsupported systems cannot reliably identify the owner.
func listener(uint16) (string, error) { return "", errors.ErrUnsupported }
