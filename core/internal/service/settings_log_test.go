package service

import (
	"strings"
	"testing"

	"github.com/thisisvista/vista-vpn/core/internal/config"
)

func TestSettingsSummary(t *testing.T) {
	cfg := config.Default()
	got := settingsSummary(cfg)
	for _, want := range []string{"relay=off", "shared_relay=off", "dns=default", "warp=fallback", "fragment=auto", "warp_sni=auto", "warp_ip=auto", "warp_endpoint=auto"} {
		if !strings.Contains(got, want) {
			t.Errorf("default settings %q lack %q", got, want)
		}
	}

	cfg.Network.APIRelay = "https://relay-secret.example.workers.dev/?key=hidden"
	cfg.Network.APIRelayEnabled = true
	cfg.Network.UpstreamProxy = "10.1.2.3:1080"
	cfg.Network.UpstreamProxyEnabled = true
	cfg.Network.UpstreamProxyUsername = "someone"
	cfg.Network.UpstreamProxyPassword = "hunter2"
	cfg.Network.HelloSplit = "sni"
	cfg.Warp.Mode = config.WarpModeOnly
	cfg.Warp.SNI = "private-sni.example"
	cfg.Warp.IP = "203.0.113.7"
	cfg.Warp.Endpoint = "private-endpoint.example:443"
	cfg.DNS.Servers = []string{"https://dns.example/dns-query"}
	cfg.DNS.FallbackToSystem = false
	got = settingsSummary(cfg)
	for _, want := range []string{"relay=own", "upstream_proxy=socks5", "warp=only", "fragment=sni", "dns=custom", "dns_fallback=off", "warp_sni=custom", "warp_ip=custom", "warp_endpoint=custom"} {
		if !strings.Contains(got, want) {
			t.Errorf("settings %q lack %q", got, want)
		}
	}
	for _, secret := range []string{"relay-secret", "hidden", "10.1.2.3", "someone", "hunter2", "dns.example", "private-sni.example", "203.0.113.7", "private-endpoint.example"} {
		if strings.Contains(got, secret) {
			t.Errorf("settings line %q shows %q", got, secret)
		}
	}
}
