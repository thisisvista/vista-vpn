package config

import "testing"

func TestSettleUpstreamProxyInfersProtocol(t *testing.T) {
  cases := []struct {
    address string
    want string
  }{
    {"http://proxy.example:8080/", UpstreamHTTP},
    {"socks5://proxy.example:1080", UpstreamSOCKS5},
    {"socks5h://proxy.example:1080", UpstreamSOCKS5},
    {"proxy.example:1080", ""},
  }
  for _, tc := range cases {
    got := SettleUpstreamProxy(Network{}, Network{UpstreamProxy: tc.address})
    if got.UpstreamProxyType != tc.want {
      t.Errorf("%q: type %q, want %q", tc.address, got.UpstreamProxyType, tc.want)
    }
    if got.UpstreamProxy == tc.address && tc.want != "" {
      t.Errorf("%q: scheme was not cleaned", tc.address)
    }
  }
}

func TestValidateUpstreamProxyRejectsUnknownProtocol(t *testing.T) {
  if err := ValidateUpstreamProxy(Network{UpstreamProxyType: "ftp"}, "127.0.0.1:10810"); err == nil {
    t.Fatal("unknown upstream proxy type accepted")
  }
}
