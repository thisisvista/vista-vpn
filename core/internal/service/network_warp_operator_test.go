package service

import (
	"context"
	"encoding/json"
	"strings"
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


func TestCachedNetworkOperatorReusesCurrentNetworkLookup(t *testing.T) {
	oldLookup := lookupNetworkOperator
	var calls int
	lookupNetworkOperator = func(context.Context) (string, string, error) {
		calls++
		return strings.Repeat("a", 64), "IR", nil
	}
	t.Cleanup(func() { lookupNetworkOperator = oldLookup })

	d := newTestDaemon(t)
	d.networkIdentity = strings.Repeat("1", 64)
	for i := 0; i < 2; i++ {
		key, country, err := d.cachedNetworkOperator(context.Background())
		if err != nil || key != strings.Repeat("a", 64) || country != "IR" {
			t.Fatalf("cached lookup = (%q, %q, %v)", key, country, err)
		}
	}
	if calls != 1 {
		t.Fatalf("lookup calls on one network = %d, want 1", calls)
	}

	d.networkIdentity = strings.Repeat("2", 64)
	if _, _, err := d.cachedNetworkOperator(context.Background()); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("lookup calls after network change = %d, want 2", calls)
	}
}
