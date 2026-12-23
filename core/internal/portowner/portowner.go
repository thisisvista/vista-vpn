// Package portowner finds the program that listens on a TCP port of this
// computer: the upstream proxy on this computer, which TUN mode must leave
// outside the VPN to prevent its own connections from looping back.
package portowner

import "errors"

// ErrNotFound means no process that can be inspected owns the listening port.
var ErrNotFound = errors.New("no program found that listens on the port")

// Listener returns the executable of the program listening on a local TCP
// port. It is unsupported on platforms where the owner cannot be identified.
func Listener(port uint16) (string, error) { return listener(port) }
