package service

import (
	"fmt"
	"net"
	"net/url"
	"strings"

	"github.com/thisisvista/vista-vpn/core/internal/config"
)

// aetherUpstreamURL converts Vista's existing SOCKS5 host:port setting into
// the URL form accepted by Aether. It is intentionally used only for the
// Mozilla-scoped WARP route; configureAPIRelay keeps the control plane on the
// user's existing upstream proxy independently.
func aetherUpstreamURL(n config.Network) (string, error) {
	address := strings.TrimSpace(n.UpstreamProxyInUse())
	if address == "" {
		return "", nil
	}
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return "", fmt.Errorf("invalid upstream SOCKS5 address: %w", err)
	}
	if host == "" || port == "" {
		return "", fmt.Errorf("invalid upstream SOCKS5 address %q", address)
	}
	u := url.URL{
		Scheme: "socks5",
		Host:   net.JoinHostPort(host, port),
	}
	if n.UpstreamProxyUsername != "" {
		u.User = url.UserPassword(n.UpstreamProxyUsername, n.UpstreamProxyPassword)
	}
	return u.String(), nil
}
