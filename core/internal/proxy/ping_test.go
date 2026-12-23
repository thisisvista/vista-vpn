package proxy

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/thisisvista/vista-vpn/core/internal/serverlist"
)

func pingTestCountries() []serverlist.Country {
	country := func(code, name, host string, locked bool) serverlist.Country {
		return serverlist.Country{Code: code, Name: name, Locked: locked, Cities: []serverlist.City{{Name: name, Servers: []serverlist.Server{{Hostname: host, Port: 2499}}}}}
	}
	return []serverlist.Country{
		country("US", "United States", "us.example", false),
		country("DE", "Germany", "de.example", false),
		country("JP", "Japan", "jp.example", true),
		country("FR", "France", "fr.example", false),
	}
}

func TestPingLocationsSortsByLatencyAndReportsFailures(t *testing.T) {
	latency := map[string]time.Duration{"us.example:2499": 180 * time.Millisecond, "de.example:2499": 40 * time.Millisecond, "jp.example:2499": 20 * time.Millisecond}
	meter := func(_ context.Context, target Candidate) (time.Duration, error) {
		if d, ok := latency[target.Addr]; ok {
			return d, nil
		}
		return 0, &proxyConnectHTTPError{statusCode: http.StatusForbidden}
	}
	results := PingLocations(context.Background(), PingTargets(pingTestCountries()), meter)
	var order []string
	for _, r := range results {
		order = append(order, r.Code)
	}
	if got := strings.Join(order, ","); got != "JP,DE,US,FR" {
		t.Fatalf("order = %s", got)
	}
	if results[0].PingMS != 20 || results[3].Error != "not allowed for this account" {
		t.Fatalf("unexpected results %+v", results)
	}

	// JP is marked locked in the server list and is still the fastest.
	best, ok := FastestLocation(results)
	if !ok || best.Code != "JP" {
		t.Fatalf("fastest = %+v, %v", best, ok)
	}
}

func TestFastestLocationSkipsFailedLocations(t *testing.T) {
	results := []LocationPing{
		{Code: "JP", Error: "not allowed for this account"},
		{Code: "GB", Error: "timeout"},
		{Code: "DE", PingMS: 90},
	}
	if best, ok := FastestLocation(results); !ok || best.Code != "DE" {
		t.Fatalf("fastest = %+v, %v", best, ok)
	}
	if _, ok := FastestLocation(results[:2]); ok {
		t.Fatal("expected no pick when every location failed")
	}
}

func TestPingErrorText(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{&proxyConnectHTTPError{statusCode: 407}, "proxy pass rejected"},
		{&proxyConnectHTTPError{statusCode: 502}, "refused (HTTP 502)"},
		{&net.DNSError{Err: "no such host"}, "DNS lookup failed"},
		{context.DeadlineExceeded, "timeout"},
		{errors.New("boom"), "unreachable"},
	} {
		if got := pingErrorText(tc.err); got != tc.want {
			t.Errorf("pingErrorText(%v) = %q, want %q", tc.err, got, tc.want)
		}
	}
}

// fakePingSession answers CONNECT after a delay, or refuses it.
type fakePingSession struct {
	delay   time.Duration
	refuse  bool
	opens   atomic.Int32
	closed  atomic.Bool
	targets []string
}

func (s *fakePingSession) OpenTunnel(authority string) (net.Conn, error) {
	s.opens.Add(1)
	s.targets = append(s.targets, authority)
	if s.refuse {
		return nil, &proxyConnectHTTPError{statusCode: http.StatusForbidden}
	}
	time.Sleep(s.delay)
	a, b := net.Pipe()
	_ = b.Close()
	return a, nil
}

func (s *fakePingSession) Close() error { s.closed.Store(true); return nil }

func TestTunnelMeterTimesConnectThroughEachLocation(t *testing.T) {
	sessions := map[string]*fakePingSession{
		"us.example": {delay: 30 * time.Millisecond},
		"jp.example": {refuse: true},
	}
	var tokens []string
	old := pingSessionDialer
	pingSessionDialer = func(u *url.URL, token string, _ time.Duration) (proxySession, error) {
		tokens = append(tokens, token)
		s, ok := sessions[u.Hostname()]
		if !ok {
			return nil, errors.New("dial failed")
		}
		return s, nil
	}
	defer func() { pingSessionDialer = old }()

	meter := TunnelMeter("pass-token")
	d, err := meter(context.Background(), Candidate{Addr: "us.example:2499"})
	if err != nil || d < 30*time.Millisecond {
		t.Fatalf("us: %v, %v", d, err)
	}
	us := sessions["us.example"]
	if us.opens.Load() != pingAttempts || !us.closed.Load() || us.targets[0] != PingTarget {
		t.Fatalf("us session: opens=%d closed=%v targets=%v", us.opens.Load(), us.closed.Load(), us.targets)
	}
	if _, err := meter(context.Background(), Candidate{Addr: "jp.example:2499"}); pingErrorText(err) != "not allowed for this account" {
		t.Fatalf("jp: %v", err)
	}
	if sessions["jp.example"].opens.Load() != 1 {
		t.Fatal("a refused CONNECT must not be retried")
	}
	if _, err := meter(context.Background(), Candidate{Addr: "fr.example:2499"}); err == nil {
		t.Fatal("expected a dial error")
	}
	for _, tok := range tokens {
		if tok != "pass-token" {
			t.Fatalf("session got token %q", tok)
		}
	}
}

func TestTunnelMeterUsesScopedDialerWhenProvided(t *testing.T) {
	old := pingSessionDialerWithDialer
	defer func() { pingSessionDialerWithDialer = old }()
	session := &fakePingSession{delay: 5 * time.Millisecond}
	called := false
	pingSessionDialerWithDialer = func(u *url.URL, token string, _ time.Duration, dialer func(context.Context, string, string) (net.Conn, error)) (proxySession, error) {
		called = true
		if dialer == nil {
			t.Fatal("expected the scoped dialer")
		}
		if token != "warp-pass" || u.Hostname() != "warp.example" {
			t.Fatalf("unexpected session args token=%q host=%q", token, u.Hostname())
		}
		return session, nil
	}
	dialer := func(context.Context, string, string) (net.Conn, error) {
		return nil, errors.New("not used by the fake session")
	}
	meter := TunnelMeter("warp-pass", dialer)
	if _, err := meter(context.Background(), Candidate{Addr: "warp.example:2499"}); err != nil {
		t.Fatal(err)
	}
	if !called || !session.closed.Load() {
		t.Fatalf("scoped session called=%v closed=%v", called, session.closed.Load())
	}
}

func TestPingSubsetIsMergedIntoEarlierResults(t *testing.T) {
	targets := PingTargets(pingTestCountries())
	subset := FilterTargets(targets, []string{"de", " JP "})
	if len(subset) != 2 || subset[0].CountryCode != "DE" || subset[1].CountryCode != "JP" {
		t.Fatalf("subset = %+v", subset)
	}
	if len(FilterTargets(targets, nil)) != len(targets) {
		t.Fatal("no codes means every location")
	}
	old := []LocationPing{{Code: "US", PingMS: 90}, {Code: "DE", PingMS: 300}, {Code: "FR", Error: "timeout"}}
	merged := MergePings(old, []LocationPing{{Code: "DE", PingMS: 40}, {Code: "JP", Error: "not allowed for this account"}})
	var got []string
	for _, p := range merged {
		got = append(got, fmt.Sprintf("%s:%d", p.Code, p.PingMS))
	}
	if strings.Join(got, ",") != "DE:40,US:90,JP:0,FR:0" {
		t.Fatalf("merged = %v", got)
	}
}

func TestPingLocationsWithRunStreamsResults(t *testing.T) {
	latency := map[string]time.Duration{
		"us.example:2499": 80 * time.Millisecond,
		"de.example:2499": 40 * time.Millisecond,
		"jp.example:2499": 20 * time.Millisecond,
		"fr.example:2499": 60 * time.Millisecond,
	}
	var updates atomic.Int32
	results := PingLocationsWithRun(context.Background(), PingTargets(pingTestCountries()), PingRun{
		Meter: func(_ context.Context, target Candidate) (time.Duration, error) {
			return latency[target.Addr], nil
		},
		OnUpdate: func(LocationPing) { updates.Add(1) },
	})
	if got := updates.Load(); got != int32(len(results)) {
		t.Fatalf("updates = %d, want %d", got, len(results))
	}
	if results[0].Code != "JP" || results[0].PingMS != 20 {
		t.Fatalf("fastest streamed result = %+v", results[0])
	}
}

func TestPingLocationsWithRunGivesUpAfterDirectFailures(t *testing.T) {
	targets := make([]Candidate, 32)
	for i := range targets {
		targets[i] = Candidate{CountryCode: fmt.Sprintf("C%02d", i), CountryName: fmt.Sprintf("Country %d", i), Addr: fmt.Sprintf("server-%d.example:2499", i)}
	}
	var calls atomic.Int32
	results := PingLocationsWithRun(context.Background(), targets, PingRun{
		GiveUpAfter: 1,
		Meter: func(context.Context, Candidate) (time.Duration, error) {
			calls.Add(1)
			return 0, errors.New("blocked")
		},
	})
	if len(results) != len(targets) {
		t.Fatalf("results = %d, want %d", len(results), len(targets))
	}
	if calls.Load() >= int32(len(targets)) {
		t.Fatalf("early give-up did not stop queued probes: calls=%d targets=%d", calls.Load(), len(targets))
	}
}

func TestPingLocationsWithRunStopsQueuedWorkOnCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var calls, updates atomic.Int32
	results := PingLocationsWithRun(ctx, PingTargets(pingTestCountries()), PingRun{
		Meter: func(context.Context, Candidate) (time.Duration, error) {
			calls.Add(1)
			return time.Millisecond, nil
		},
		OnUpdate: func(LocationPing) { updates.Add(1) },
	})
	if calls.Load() != 0 {
		t.Fatalf("meter called %d times after cancellation", calls.Load())
	}
	if updates.Load() != int32(len(results)) {
		t.Fatalf("updates = %d, want %d", updates.Load(), len(results))
	}
	for _, result := range results {
		if result.Error != "timeout" {
			t.Fatalf("cancelled result = %+v", result)
		}
	}
}
