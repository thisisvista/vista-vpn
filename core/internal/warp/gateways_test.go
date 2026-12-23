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
	probeAutomaticSNI = func(_ context.Context, gateway, _ string) (bool, error) {
		if gateway == "192.0.2.2:443" {
			return true, errors.New("blocked")
		}
		return true, nil
	}
	got, silent := checkPreferredGateways(context.Background(), []string{
		"192.0.2.1:443", "192.0.2.2:443", "192.0.2.3:443",
	}, "example.com")
	if len(got) != 2 || got[0] == "192.0.2.2:443" || got[1] == "192.0.2.2:443" {
		t.Fatalf("unexpected responding gateways: %#v", got)
	}
	if len(silent) != 1 || silent[0] != "192.0.2.2:443" {
		t.Fatalf("unexpected silent gateways: %#v", silent)
	}
}

func TestCheckPreferredGatewaysRecordsAllMissesWhenNoneAnswer(t *testing.T) {
	old := probeAutomaticSNI
	defer func() { probeAutomaticSNI = old }()
	probeAutomaticSNI = func(context.Context, string, string) (bool, error) {
		return true, errors.New("blocked")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	got, silent := checkPreferredGateways(ctx, []string{
		"192.0.2.1:443", "192.0.2.2:443",
	}, "example.com")
	if len(got) != 0 {
		t.Fatalf("expected no responding gateways, got %#v", got)
	}
	if len(silent) != 2 || silent[0] != "192.0.2.1:443" || silent[1] != "192.0.2.2:443" {
		t.Fatalf("expected every nonresponding gateway to be recorded, got %#v", silent)
	}
}

func TestCheckPreferredGatewaysSkipsInvalidAddresses(t *testing.T) {
	old := probeAutomaticSNI
	defer func() { probeAutomaticSNI = old }()
	calls := 0
	probeAutomaticSNI = func(context.Context, string, string) (bool, error) {
		calls++
		return true, nil
	}
	got, silent := checkPreferredGateways(context.Background(), []string{
		"example.com:443", "192.0.2.1:443",
	}, "example.com")
	if calls != 1 || len(got) != 1 || got[0] != "192.0.2.1:443" || len(silent) != 0 {
		t.Fatalf("calls=%d answered=%#v silent=%#v", calls, got, silent)
	}
}
