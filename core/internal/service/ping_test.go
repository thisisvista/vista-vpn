package service

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/thisisvista/vista-vpn/core/internal/proxy"
)

func TestUpdatePingSkips(t *testing.T) {
	now := time.Now()
	skip := map[string]time.Time{}
	results := []proxy.LocationPing{
		{Code: "US", PingMS: 90},
		{Code: "DE", PingMS: 240},
		{Code: "FR", Error: "timeout"},
	}
	updatePingSkips(skip, results, now)
	if _, ok := skip["US"]; ok {
		t.Fatal("fast location was cached as skipped")
	}
	for _, code := range []string{"DE", "FR"} {
		if got := skip[code]; !got.Equal(now.Add(slowPingSkip)) {
			t.Fatalf("%s skip expiry = %v", code, got)
		}
	}
	if !shouldSkipPing(now, skip["DE"]) || shouldSkipPing(skip["DE"], skip["DE"]) {
		t.Fatal("skip window did not expire at the expected boundary")
	}
}

func TestUpdatePingSkipsDoesNotCacheWhenAllFail(t *testing.T) {
	now := time.Now()
	skip := map[string]time.Time{}
	updatePingSkips(skip, []proxy.LocationPing{
		{Code: "US", Error: "timeout"},
		{Code: "DE", Error: "unreachable"},
	}, now)
	if len(skip) != 0 {
		t.Fatalf("all-failed measurement was cached: %#v", skip)
	}
}

func TestPingNetworkKeyIncludesWarpRoute(t *testing.T) {
	at := time.Unix(123, 456)
	direct := pingNetworkKey(7, at, false)
	warp := pingNetworkKey(7, at, true)
	if direct == warp {
		t.Fatal("switching between direct and WARP must invalidate ping skips")
	}
	if direct == pingNetworkKey(8, at, false) {
		t.Fatal("network changes must invalidate ping skips")
	}
}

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
