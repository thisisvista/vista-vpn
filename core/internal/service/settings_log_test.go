package service

import (
	"strings"
	"testing"

	"github.com/thisisvista/vista-vpn/core/internal/config"
)

func TestSettingsSummary(t *testing.T) {
	cfg := config.Default()
	got := settingsSummary(cfg)
	for _, want := range []string{"relay=off", "shared_relay=off", "dns=default", "warp=fallback", "fragment=auto"} {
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
	cfg.DNS.Servers = []string{"https://dns.example/dns-query"}
	cfg.DNS.FallbackToSystem = false
	got = settingsSummary(cfg)
	for _, want := range []string{"relay=own", "upstream_proxy=socks5", "warp=only", "fragment=sni", "dns=custom", "dns_fallback=off"} {
		if !strings.Contains(got, want) {
			t.Errorf("settings %q lack %q", got, want)
		}
	}
	for _, secret := range []string{"relay-secret", "hidden", "10.1.2.3", "someone", "hunter2", "dns.example"} {
		if strings.Contains(got, secret) {
			t.Errorf("settings line %q shows %q", got, secret)
		}
	}
}
