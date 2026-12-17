package proxy

import (
	"net"
	"net/netip"
	"net/url"
	"testing"
)

func TestParseEdge(t *testing.T) {
	for _, tc := range []struct {
		spec string
		want string
		ok   bool
		bad  bool
	}{
		{spec: "", ok: false},
		{spec: "192.0.2.7", want: "192.0.2.7/32", ok: true},
		{spec: "192.0.2.0/24", want: "192.0.2.0/24", ok: true},
		{spec: "2001:db8::1", want: "2001:db8::1/128", ok: true},
		{spec: "not-an-ip", bad: true},
	} {
		got, ok, err := ParseEdge(tc.spec)
		if tc.bad {
			if err == nil {
				t.Fatalf("ParseEdge(%q) expected error", tc.spec)
			}
			continue
		}
		if err != nil || ok != tc.ok {
			t.Fatalf("ParseEdge(%q) = %v, %t, %v", tc.spec, got, ok, err)
		}
		if ok && got.String() != tc.want {
			t.Fatalf("ParseEdge(%q) = %s, want %s", tc.spec, got, tc.want)
		}
	}
}

func TestCustomEdgeAddressOnlyRecommendedHost(t *testing.T) {
	if err := SetEdge("192.0.2.0/24"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = SetEdge("") })
	u, _ := url.Parse("https://recommended-edge-test.fastly-masque.net:2499")
	noteRecommended(u, true)

	got := customEdgeAddress("recommended-edge-test.fastly-masque.net:2499")
	host, port, err := net.SplitHostPort(got)
	if err != nil || port != "2499" {
		t.Fatalf("custom edge address = %q, err=%v", got, err)
	}
	ip, err := netip.ParseAddr(host)
	if err != nil || !netip.MustParsePrefix("192.0.2.0/24").Contains(ip) {
		t.Fatalf("custom edge IP %q is outside configured range", host)
	}
	if got := customEdgeAddress("other-location.fastly-masque.net:2499"); got != "other-location.fastly-masque.net:2499" {
		t.Fatalf("non-recommended host was changed: %q", got)
	}
}
