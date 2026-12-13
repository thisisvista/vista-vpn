package warp

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestCheckPreferredGatewaysKeepsOnlyRespondingGateways(t *testing.T) {
	old := probeAutomaticSNI
	defer func() { probeAutomaticSNI = old }()
	probeAutomaticSNI = func(_ context.Context, gateway, _ string) error {
		if gateway == "192.0.2.2:443" { return errors.New("blocked") }
		return nil
	}
	got := checkPreferredGateways(context.Background(), []string{
		"192.0.2.1:443", "192.0.2.2:443", "192.0.2.3:443",
	}, "example.com")
	if len(got) != 2 || got[0] == "192.0.2.2:443" || got[1] == "192.0.2.2:443" {
		t.Fatalf("unexpected responding gateways: %#v", got)
	}
}

func TestCheckPreferredGatewaysReturnsEmptyWhenNoneAnswer(t *testing.T) {
	old := probeAutomaticSNI
	defer func() { probeAutomaticSNI = old }()
	probeAutomaticSNI = func(context.Context, string, string) error { return errors.New("blocked") }
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if got := checkPreferredGateways(ctx, []string{"192.0.2.1:443"}, "example.com"); len(got) != 0 {
		t.Fatalf("expected no gateways, got %#v", got)
	}
}

func TestCheckPreferredGatewaysSkipsInvalidAddresses(t *testing.T) {
	old := probeAutomaticSNI
	defer func() { probeAutomaticSNI = old }()
	calls := 0
	probeAutomaticSNI = func(context.Context, string, string) error { calls++; return nil }
	got := checkPreferredGateways(context.Background(), []string{"example.com:443", "192.0.2.1:443"}, "example.com")
	if calls != 1 || len(got) != 1 || got[0] != "192.0.2.1:443" {
		t.Fatalf("calls=%d gateways=%#v", calls, got)
	}
}
