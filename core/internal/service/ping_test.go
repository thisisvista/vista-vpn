package service

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/thisisvista/vista-vpn/core/internal/config"
	"github.com/thisisvista/vista-vpn/core/internal/proxy"
)

// Without a running proxy a measurement needs an account for its pass.
func TestLocationPingNeedsAnAccount(t *testing.T) {
	d := newTestDaemon(t)
	rec := newDashboardClient(t, d).do(http.MethodPost, "/api/locations/ping", map[string]any{})
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "no enabled accounts") {
		t.Fatalf("got %d %s", rec.Code, rec.Body.String())
	}
}

func TestLocationsExposeWhetherLastPingUsedWarp(t *testing.T) {
	d := newTestDaemon(t)
	d.mu.Lock()
	d.pingedViaWarp = true
	d.mu.Unlock()

	rec := newDashboardClient(t, d).do(http.MethodGet, "/api/locations", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "\"pinged_through_warp\":true") {
		t.Fatalf("GET /api/locations did not expose WARP route metadata: %d %s", rec.Code, rec.Body.String())
	}
}

func TestSetLocationEndpoint(t *testing.T) {
	d := newTestDaemon(t)
	client := newDashboardClient(t, d)
	if rec := client.do(http.MethodPost, "/api/location", map[string]string{"country": "fastest"}); rec.Code != http.StatusOK {
		t.Fatalf("got %d %s", rec.Code, rec.Body.String())
	}
	if got := d.config().Proxy.Country; got != proxy.FastestCountry {
		t.Fatalf("country = %q", got)
	}

	// A refused location's failure goes with it: the recommended location
	// starts afresh.
	d.mu.Lock()
	d.connectFailure = proxy.FailureLocationRefused
	d.mu.Unlock()
	if rec := client.do(http.MethodPost, "/api/location", map[string]string{"country": ""}); rec.Code != http.StatusOK {
		t.Fatalf("got %d %s", rec.Code, rec.Body.String())
	}
	d.mu.Lock()
	failure := d.connectFailure
	d.mu.Unlock()
	if got := d.config().Proxy.Country; got != "" || failure != "" {
		t.Fatalf("country = %q, connect_failure = %q", got, failure)
	}
}

func TestOffProxyPingWARPPolicy(t *testing.T) {
	for _, tc := range []struct {
		name string
		mode string
		remembered bool
		directFailed bool
		aether bool
		want bool
	}{
		{name: "remembered WARP network starts through WARP", mode: "fallback", remembered: true, aether: true, want: true},
		{name: "remembered WARP operator starts through WARP", mode: "fallback", remembered: true, aether: true, want: true},
		{name: "unanswered Direct round retries through WARP", mode: "fallback", directFailed: true, aether: true, want: true},
		{name: "WARP Always starts through WARP", mode: "always", aether: true, want: true},
		{name: "WARP Always without Aether cannot start WARP", mode: "always", want: false},
		{name: "successful Direct does not start WARP", mode: "fallback", aether: true, want: false},
		{name: "WARP off does not start WARP", mode: "off", directFailed: true, aether: true, want: false},
		{name: "missing Aether does not start WARP", mode: "fallback", directFailed: true, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := shouldTryOffPingWarp(tc.mode, tc.remembered, tc.directFailed, tc.aether); got != tc.want {
				t.Fatalf("shouldTryOffPingWarp() = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestPingWarpOnlyPolicy(t *testing.T) {
	for _, tc := range []struct {
		mode string
		temporary bool
		engineOnly bool
		want bool
	}{
		{mode: "only", want: true},
		{mode: "fallback", temporary: true, want: true},
		{mode: "fallback", engineOnly: true, want: true},
		{mode: "fallback", want: false},
		{mode: "off", want: false},
	} {
		if got := pingIsWarpOnly(tc.mode, tc.temporary, tc.engineOnly); got != tc.want {
			t.Errorf("pingIsWarpOnly(%q, %t, %t) = %t, want %t", tc.mode, tc.temporary, tc.engineOnly, got, tc.want)
		}
	}
}

func TestPingHasAnswer(t *testing.T) {
	if pingHasAnswer(nil) {
		t.Fatal("empty result has no answer")
	}
	if pingHasAnswer([]proxy.LocationPing{{Code: "NL", Error: "timeout"}}) {
		t.Fatal("failed result is not an answer")
	}
	if !pingHasAnswer([]proxy.LocationPing{{Code: "NL", PingMS: 42}}) {
		t.Fatal("successful result should count as an answer")
	}
}

func TestPingRouteKeySeparatesDirectAndWarp(t *testing.T) {
	const network = "wifi-fingerprint"
	if got := pingRouteKey(network, false); got != network {
		t.Fatalf("Direct route key = %q, want %q", got, network)
	}
	if got := pingRouteKey(network, true); got != network+" via WARP" {
		t.Fatalf("WARP route key = %q", got)
	}
	if pingRouteKey(network, false) == pingRouteKey(network, true) {
		t.Fatal("Direct and WARP measurements must not share the slow-location cache")
	}
}

func TestPingSkipActive(t *testing.T) {
	now := time.Now()
	until := now.Add(time.Minute)
	if !pingSkipActive(false, now, until, true) {
		t.Fatal("automatic run should reuse a still-fresh slow result")
	}
	if pingSkipActive(true, now, until, true) {
		t.Fatal("manual fresh run must retest the location")
	}
	if pingSkipActive(false, now, now, true) {
		t.Fatal("expired skip must not hide a location")
	}
	if pingSkipActive(false, now, until, false) {
		t.Fatal("a location without a skip record must be measured")
	}
}

func TestPingNetworkKeyUsesPhysicalIdentityOrGeneration(t *testing.T) {
	d := &Daemon{}
	d.networkIdentity = "wifi-fingerprint"
	if got := d.pingNetworkKey(); got != "wifi-fingerprint" {
		t.Fatalf("network key = %q", got)
	}
	if got := d.currentPingNetworkKey(); got != "wifi-fingerprint" {
		t.Fatalf("current route key = %q", got)
	}
	d.networkIdentity = ""
	d.networkChanges.Store(7)
	if got := d.pingNetworkKey(); got != "generation:7" {
		t.Fatalf("fallback network key = %q", got)
	}
	if got := d.currentPingNetworkKey(); got != "generation:7" {
		t.Fatalf("current fallback route key = %q", got)
	}
}

func TestLocationPingStreamWithoutAccountReturnsConflict(t *testing.T) {
	d := newTestDaemon(t)
	rec := newDashboardClient(t, d).do(
		http.MethodPost,
		"/api/locations/ping",
		map[string]any{"stream": true},
	)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "no enabled accounts") {
		t.Fatalf("got %d %s", rec.Code, rec.Body.String())
	}
}

func TestNetworkChangeInvalidatesLocationPingAge(t *testing.T) {
	d := newTestDaemon(t)
	d.mu.Lock()
	d.pings = []proxy.LocationPing{{Code: "NL", PingMS: 40}}
	d.pingedAt = time.Now()
	d.pingedViaWarp = true
	d.mu.Unlock()

	d.networkChange(false)

	d.mu.Lock()
	at := d.pingedAt
	d.mu.Unlock()
	if !at.IsZero() {
		t.Fatalf("ping timestamp survived network change: %s", at)
	}
	if d.pingsViaWarp() {
		t.Fatal("WARP route marker survived network change")
	}
}

func TestPingsViaWarpReportsLastMeasurementRoute(t *testing.T) {
	d := &Daemon{}
	if d.pingsViaWarp() {
		t.Fatal("zero-value daemon must not report a WARP measurement")
	}
	d.mu.Lock()
	d.pingedViaWarp = true
	d.mu.Unlock()
	if !d.pingsViaWarp() {
		t.Fatal("WARP measurement route was not reported")
	}
}


func TestCanStartOffWarpPingRequiresOffAndNoEngine(t *testing.T) {
	d := newTestDaemon(t)
	d.mu.Lock()
	d.off = true
	d.engine = nil
	d.mu.Unlock()
	if !d.canStartOffWarpPing() {
		t.Fatal("off proxy without an engine should allow a temporary WARP ping")
	}

	d.mu.Lock()
	d.off = false
	d.mu.Unlock()
	if d.canStartOffWarpPing() {
		t.Fatal("an on proxy must not start a temporary off-proxy WARP engine")
	}

	d.mu.Lock()
	d.off = true
	d.engine = &proxyEngine{}
	d.mu.Unlock()
	if d.canStartOffWarpPing() {
		t.Fatal("a published proxy engine must prevent a temporary WARP engine")
	}
}


func TestWarpAllowedMatchesArmanEligibility(t *testing.T) {
	d := newTestDaemon(t)
	d.aetherBinaryPath = "/test/aether"
	if !d.warpAllowed(config.Config{}) {
		t.Fatal("WARP should be available on a direct network when Aether is bundled")
	}
	if !d.warpOnlyAvailable(config.Config{Warp: config.Warp{Mode: config.WarpModeOnly}, Network: config.Network{UpstreamProxyEnabled: true, UpstreamProxy: "127.0.0.1:1080"}}) {
		t.Fatal("WARP Only must remain available with an upstream proxy, matching Arman's warpOnly")
	}
	d.warpChosen.Store(true)
	if !d.warpOnlyAvailable(config.Config{Network: config.Network{UpstreamProxyEnabled: true, UpstreamProxy: "127.0.0.1:1080"}}) {
		t.Fatal("the temporary WARP choice must remain available with an upstream proxy")
	}
	d.warpChosen.Store(false)
	cfg := config.Config{Network: config.Network{
		UpstreamProxyEnabled: true,
		UpstreamProxy: "127.0.0.1:1080",
	}}
	if d.warpAllowed(cfg) {
		t.Fatal("an active upstream proxy must disable WARP, matching Arman's warpWanted")
	}
	d.aetherBinaryPath = ""
	if d.warpAllowed(config.Config{}) {
		t.Fatal("WARP must be unavailable when Aether is not bundled")
	}
}


func TestCancelOffWarpPingCancelsActiveMeasurement(t *testing.T) {
	d := newTestDaemon(t)
	ctx, cancel := context.WithCancel(context.Background())
	d.offWarpPingMu.Lock()
	d.offWarpPingCancel = cancel
	d.offWarpPingMu.Unlock()

	d.cancelOffWarpPing()
	if ctx.Err() == nil {
		t.Fatal("active off-proxy WARP Ping was not cancelled")
	}
}
