package service

import (
	"testing"

	"github.com/thisisvista/vista-vpn/core/internal/config"
)

func TestAetherUpstreamURL(t *testing.T) {
	tests := []struct {
		name string
		network config.Network
		want string
		wantErr bool
	}{
		{
			name: "disabled proxy is not forwarded",
			network: config.Network{
				UpstreamProxy: "127.0.0.1:1080",
				UpstreamProxyUsername: "user",
				UpstreamProxyPassword: "secret",
			},
			want: "",
		},
		{
			name: "enabled proxy without credentials",
			network: config.Network{
				UpstreamProxyEnabled: true,
				UpstreamProxy: "127.0.0.1:1080",
			},
			want: "socks5://127.0.0.1:1080",
		},
		{
			name: "credentials are URL escaped",
			network: config.Network{
				UpstreamProxyEnabled: true,
				UpstreamProxy: "proxy.example:1080",
				UpstreamProxyUsername: "user@name",
				UpstreamProxyPassword: "p:/?#word",
			},
			want: "socks5://user%40name:p%3A%2F%3F%23word@proxy.example:1080",
		},
		{
			name: "IPv6 address",
			network: config.Network{
				UpstreamProxyEnabled: true,
				UpstreamProxy: "[2001:db8::1]:1080",
			},
			want: "socks5://[2001:db8::1]:1080",
		},
		{
			name: "invalid address",
			network: config.Network{
				UpstreamProxyEnabled: true,
				UpstreamProxy: "not-an-address",
			},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := aetherUpstreamURL(tt.network)
			if (err != nil) != tt.wantErr {
				t.Fatalf("aetherUpstreamURL() error = %v, wantErr %t", err, tt.wantErr)
			}
			if got != tt.want {
				t.Fatalf("aetherUpstreamURL() = %q, want %q", got, tt.want)
			}
		})
	}
}
