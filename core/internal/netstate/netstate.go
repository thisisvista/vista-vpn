// Package netstate tells whether the computer is connected to a network:
// an adapter that is up and has a default gateway (Windows) or a default
// route (Linux). It sends nothing; a network without internet access, or
// behind a captive portal, counts as connected.
package netstate

import (
	"crypto/sha256"
	"encoding/hex"
	"net"
	"slices"
	"strings"
	"sync/atomic"
)

// reported is the state the host reported (Report): 0 none, 1 connected,
// 2 not connected.
var reported atomic.Int32

// Report sets the network state from the host, which knows it better: on
// Android apps may not read the route table, so the app reports what
// Android's connectivity service says.
func Report(connected bool) {
	SetLabel("")
	if connected {
		reported.Store(1)
	} else {
		reported.Store(2)
	}
}

// ReportedDown reports whether the host said no network is connected (the
// phone: no Wi-Fi and no mobile data). Only a report counts: the system
// is not asked.
func ReportedDown() bool { return reported.Load() == 2 }

// Connected reports whether a network is connected: as reported, else
// read from the system. When the state cannot be read, and on other
// platforms, it reports true, so a failed check never holds the program
// back.
func Connected() bool {
	switch reported.Load() {
	case 1:
		return true
	case 2:
		return false
	}
	return connected()
}

// Current names the networks this computer is connected to (their
// interfaces, addresses, and gateways), "" for none, so a change can be
// noticed by comparing two readings; ok is false where it cannot be read
// (macOS, Android). It sends nothing.
func Current() (name string, ok bool) { return current() }


// label is the opaque network operator key, when the service has identified it.
var label atomic.Pointer[string]

// SetLabel sets the current network's stable operator label. An empty value
// clears it when the physical network changes.
func SetLabel(value string) {
	value = strings.TrimSpace(value)
	if value == "" {
		label.Store(nil)
		return
	}
	label.Store(&value)
}

// Label returns the current network's operator label, if known.
func Label() string {
	if value := label.Load(); value != nil {
		return *value
	}
	return ""
}

// RouteIdentity is a one-way identity for the current host route. It is empty
// when the platform cannot read its network interfaces and default route.
func RouteIdentity() string {
	if ReportedDown() {
		return ""
	}
	name, ok := Current()
	if ok && strings.TrimSpace(name) != "" {
		sum := sha256.Sum256([]byte(name))
		return hex.EncodeToString(sum[:])
	}
	// Android and macOS may not expose a default route through Current().
	// Fall back to the active interfaces' non-link-local addresses, while
	// excluding VPN and loopback interfaces.
	interfaces, err := net.Interfaces()
	if err != nil {
		return ""
	}
	var parts []string
	for _, iface := range interfaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&(net.FlagLoopback|net.FlagPointToPoint) != 0 {
			continue
		}
		addresses, _ := iface.Addrs()
		for _, address := range addresses {
			ip, _, parseErr := net.ParseCIDR(address.String())
			if parseErr == nil && ip != nil && ip.IsGlobalUnicast() {
				parts = append(parts, iface.Name+"="+ip.String())
			}
		}
	}
	if len(parts) == 0 {
		return ""
	}
	slices.Sort(parts)
	sum := sha256.Sum256([]byte(strings.Join(parts, ";")))
	return hex.EncodeToString(sum[:])
}
