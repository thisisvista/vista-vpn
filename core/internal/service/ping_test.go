package service

import (
	"net/http"
	"strings"
	"testing"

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

func TestAutomaticFastestSelected(t *testing.T) {
	cases := []struct {
		server, country string
		want             bool
	}{
		{server: "", country: proxy.FastestCountry, want: true},
		{server: "", country: " FASTEST ", want: true},
		{server: "", country: "DE", want: false},
		{server: "proxy.example:443", country: proxy.FastestCountry, want: false},
	}
	for _, tc := range cases {
		if got := automaticFastestSelected(tc.server, tc.country); got != tc.want {
			t.Errorf("automaticFastestSelected(%q, %q) = %t, want %t", tc.server, tc.country, got, tc.want)
		}
	}
}

func TestFastestReconnectLocationSkipsRecommended(t *testing.T) {
	results := []proxy.LocationPing{
		{Code: "REC", PingMS: 80},
		{Code: "DE", PingMS: 120},
		{Code: "NL", PingMS: 95},
	}
	got, ok := fastestReconnectLocation(results)
	if !ok || got.Code != "NL" {
		t.Fatalf("fastestReconnectLocation() = (%+v, %t), want NL", got, ok)
	}
}

func TestFastestReconnectLocationRequiresPhysicalCountry(t *testing.T) {
	results := []proxy.LocationPing{
		{Code: "REC", PingMS: 80, Recommended: true},
		{Code: "DE", Error: "timeout"},
	}
	if got, ok := fastestReconnectLocation(results); ok {
		t.Fatalf("fastestReconnectLocation() = (%+v, true), want no physical result", got)
	}
}
