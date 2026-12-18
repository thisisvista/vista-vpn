package service

import (
	"encoding/json"
	"testing"
	"time"
)

func TestParseOperatorASN(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw json.RawMessage
		want string
		bad  bool
	}{
		{name: "Cloudflare numeric ASN", raw: json.RawMessage(`13335`), want: "13335"},
		{name: "ipwho string ASN", raw: json.RawMessage(`"AS13335"`), want: "13335"},
		{name: "ipwho numeric ASN", raw: json.RawMessage(`"13335"`), want: "13335"},
		{name: "zero ASN", raw: json.RawMessage(`0`), bad: true},
		{name: "missing ASN", raw: nil, bad: true},
		{name: "invalid ASN", raw: json.RawMessage(`"AS-UNKNOWN"`), bad: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parseOperatorASN(tc.raw)
			if tc.bad {
				if err == nil { t.Fatalf("expected invalid ASN, got %q", got) }
				return
			}
			if err != nil || got != tc.want { t.Fatalf("parseOperatorASN() = %q, %v; want %q", got, err, tc.want) }
		})
	}
}

func TestOperatorKeyIsOneWayAndStable(t *testing.T) {
	first := operatorKeyFromASN("13335")
	if first == "" || first != operatorKeyFromASN("13335") { t.Fatal("operator key must be stable") }
	if first == operatorKeyFromASN("12345") { t.Fatal("different ASNs must have different keys") }
	if len(first) != 64 { t.Fatalf("operator key length = %d, want SHA-256 hex", len(first)) }
}

func TestParseCloudflareOperatorDisplay(t *testing.T) {
	name, country, err := parseCloudflareOperatorDisplay([]byte(`{"asn":44244,"asOrganization":"Mobile Communication Company of Iran","country":"IR"}`))
	if err != nil {
		t.Fatal(err)
	}
	if name != "Mobile Communication Company of Iran (AS44244)" || country != "IR" {
		t.Fatalf("got %q, %q", name, country)
	}

	name, country, err = parseCloudflareOperatorDisplay([]byte(`{"asn":13335,"asOrganization":"","country":"XX"}`))
	if err != nil {
		t.Fatal(err)
	}
	if name != "AS13335" || country != "" {
		t.Fatalf("unknown country should be omitted; got %q, %q", name, country)
	}

	if _, _, err := parseCloudflareOperatorDisplay([]byte(`{"asn":0,"asOrganization":"Unknown","country":"IR"}`)); err == nil {
		t.Fatal("invalid ASN must be rejected")
	}
}

func TestWarpFallbackHeadStartMatchesArmanNetworkPolicy(t *testing.T) {
	for _, tc := range []struct { country string; want time.Duration }{
		{country: "IR", want: 2 * time.Second},
		{country: "ir", want: 2 * time.Second},
		{country: "NL", want: 5 * time.Second},
		{country: "", want: 5 * time.Second},
	} {
		if got := warpFallbackHeadStart(tc.country); got != tc.want {
			t.Errorf("warpFallbackHeadStart(%q) = %s, want %s", tc.country, got, tc.want)
		}
	}
}
