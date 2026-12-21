package service

import (
	"fmt"
	"slices"
	"strings"

	"github.com/thisisvista/vista-vpn/core/internal/config"
)

// settingsSummary is a privacy-safe one-line snapshot of connection settings.
// It records modes and switches only: never relay URLs, proxy addresses,
// usernames, passwords, DNS hostnames, or other user-supplied endpoints.
func settingsSummary(cfg config.Config) string {
	n := cfg.Network
	onOff := func(on bool) string {
		if on { return "on" }
		return "off"
	}
	orDefault := func(value, fallback string) string {
		if strings.TrimSpace(value) == "" { return fallback }
		return value
	}
	configured := func(value string) string {
		if strings.TrimSpace(value) == "" { return "auto" }
		return "custom"
	}

	warpMode := orDefault(cfg.Warp.Mode, config.WarpModeFallback)
	relay := "off"
	switch {
	case n.APIRelayInUse() != "":
		relay = "own"
	case strings.TrimSpace(n.APIRelay) != "":
		relay = "off(own_saved)"
	}
	upstream := "off"
	if n.UpstreamProxyInUse() != "" {
		upstream = "socks5"
	}
	dns := "custom"
	switch {
	case len(cfg.DNS.Servers) == 0:
		dns = "system"
	case slices.Equal(cfg.DNS.Servers, config.DefaultDNSServers):
		dns = "default"
	}
	routing := "off"
	if cfg.Routing.Enabled {
		routing = orDefault(cfg.Routing.Region, "on")
	}

	return fmt.Sprintf(
		"location=%s transport=%s ip=%s fragment=%s edge=%s relay=%s shared_relay=%s ech=%s"+
			" warp=%s warp_sni=%s warp_ip=%s warp_endpoint=%s warp_way=%s warp_scan=%s warp_mtu=%s"+
			" warp_fingerprint=%s warp_transport=%s warp_noize=%s upstream_proxy=%s dns=%s"+
			" dns_fallback=%s routing=%s mode=%s mtu=%d quic=%s",
		orDefault(cfg.Proxy.Country, "auto"),
		orDefault(cfg.Proxy.Transport, "h2"),
		orDefault(cfg.Proxy.IPVersion, "auto"),
		orDefault(n.HelloSplit, "off"),
		onOff(strings.TrimSpace(n.Edge) != ""),
		relay,
		onOff(n.SharedRelayInUse()),
		orDefault(n.APIRelayECH, "on"),
		warpMode,
		configured(cfg.Warp.SNI),
		configured(cfg.Warp.IP),
		configured(cfg.Warp.Endpoint),
		orDefault(cfg.Warp.Way, "auto"),
		orDefault(cfg.Warp.Scan, "auto"),
		func() string {
			if cfg.Warp.MTU == 0 { return "auto" }
			return fmt.Sprint(cfg.Warp.MTU)
		}(),
		orDefault(cfg.Warp.Fingerprint, "auto"),
		orDefault(cfg.Warp.Transport, "h2"),
		orDefault(cfg.Warp.Noize, "auto"),
		upstream,
		dns,
		onOff(cfg.DNS.FallbackToSystem || len(cfg.DNS.Servers) == 0),
		routing,
		orDefault(cfg.SystemProxy.Mode, "clear"),
		cfg.Tun.MTU,
		onOff(cfg.Tun.QUIC),
	)
}
