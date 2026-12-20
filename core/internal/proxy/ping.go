package proxy

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/thisisvista/vista-vpn/core/internal/serverlist"
)

// FastestCountry is the proxy.country value that picks the location with
// the lowest measured latency at every engine start.
const FastestCountry = "fastest"

const (
	// PingTarget is reached through every location; Google answers close to
	// every exit, so the time mostly reflects the path to that exit.
	PingTarget = "www.google.com:443"

	pingAttempts = 2

	pingSessionTimeout = 12 * time.Second

	pingParallel = 8

	pingTotalLimit = 2 * time.Minute
)

// LocationPing is the latency of one location: the time a CONNECT to
// PingTarget takes through that location's proxy, on an already established
// session (best of pingAttempts).
//
// Every location's server is on Fastly's anycast network, so the handshake
// with the server reaches the same nearby Fastly edge for every location and
// says nothing about the location. A CONNECT travels on to the exit and back,
// which is the delay applications see.
type LocationPing struct {
	Code        string `json:"code"`
	Name        string `json:"name"`
	City        string `json:"city,omitempty"`
	Server      string `json:"server"`
	Recommended bool   `json:"recommended"`
	PingMS      int64  `json:"ping_ms,omitempty"`
	Error       string `json:"error,omitempty"`
	// Cached marks a previous measurement kept because this location was slow
	// or did not answer during the current automatic test.
	Cached bool `json:"cached,omitempty"`
}

func (p LocationPing) OK() bool { return p.Error == "" && p.PingMS > 0 }

// PingTargets returns one candidate per location, in server-list order.
func PingTargets(countries []serverlist.Country) []Candidate {
	seen := make(map[string]bool)
	var out []Candidate
	for _, candidate := range ConnectCandidates(countries) {
		code := strings.ToUpper(strings.TrimSpace(candidate.CountryCode))
		if code == "" || seen[code] {
			continue
		}
		seen[code] = true
		out = append(out, candidate)
	}
	return out
}

// pingMeter measures one location.
type pingMeter func(ctx context.Context, target Candidate) (time.Duration, error)

// pingSessionDialer opens a measurement session; tests replace it.
var pingSessionDialer = func(proxyURL *url.URL, token string, timeout time.Duration) (proxySession, error) {
	return dialH2ProxySession(proxyURL, token, timeout)
}

// pingSessionDialerWithDialer is the scoped-route equivalent used when a
// network has already selected WARP. Tests replace it to verify that the
// location probe uses the requested route without opening a real tunnel.
var pingSessionDialerWithDialer = func(proxyURL *url.URL, token string, timeout time.Duration, dialer func(context.Context, string, string) (net.Conn, error)) (proxySession, error) {
	return dialH2ProxySessionWithDialer(proxyURL, token, timeout, dialer)
}

// TunnelMeter measures through a fresh HTTP/2 session per location, using
// the given proxy pass. Only the CONNECT round trips are timed. When a
// scoped dialer is supplied, the connection to each location uses that
// route (for example, Aether/WARP) rather than the phone's direct network.
func TunnelMeter(token string, scopedDialers ...func(context.Context, string, string) (net.Conn, error)) pingMeter {
	var scopedDialer func(context.Context, string, string) (net.Conn, error)
	if len(scopedDialers) > 0 {
		scopedDialer = scopedDialers[0]
	}
	return func(ctx context.Context, target Candidate) (time.Duration, error) {
		proxyURL, err := NormalizeURL(target.Addr)
		if err != nil {
			return 0, err
		}
		var session proxySession
		if scopedDialer != nil {
			session, err = pingSessionDialerWithDialer(proxyURL, token, pingSessionTimeout, scopedDialer)
		} else {
			session, err = pingSessionDialer(proxyURL, token, pingSessionTimeout)
		}
		if err != nil {
			return 0, err
		}
		defer session.Close()
		best := time.Duration(0)
		var lastErr error
		for attempt := 0; attempt < pingAttempts && ctx.Err() == nil; attempt++ {
			start := time.Now()
			conn, err := session.OpenTunnel(PingTarget)
			elapsed := time.Since(start)
			if err != nil {
				lastErr = err
				var connectErr *proxyConnectHTTPError
				if errors.As(err, &connectErr) {
					break // a refusal does not change on retry
				}
				continue
			}
			_ = conn.Close()
			if best == 0 || elapsed < best {
				best = elapsed
			}
		}
		if best > 0 {
			return best, nil
		}
		if lastErr == nil {
			lastErr = context.DeadlineExceeded
		}
		return 0, lastErr
	}
}

// PingRun describes a location measurement and optional live progress.
type PingRun struct {
	Meter pingMeter
	// OnUpdate receives each location as soon as its result is known.
	OnUpdate func(LocationPing)
	// GiveUpAfter ends a direct probe round once this many locations fail
	// without any answer. Automatic can then retry the round through WARP.
	GiveUpAfter int
}

// PingLocations keeps the simple batch API used by existing callers and tests.
func PingLocations(ctx context.Context, targets []Candidate, meter pingMeter) []LocationPing {
	return PingLocationsWithRun(ctx, targets, PingRun{Meter: meter})
}

// PingLocationsWithRun measures locations concurrently and reports results
// as they arrive. A cancelled request stops queued probes; active probes
// observe the same context and finish within their own timeout.
func PingLocationsWithRun(ctx context.Context, targets []Candidate, run PingRun) []LocationPing {
	ctx, cancel := context.WithTimeout(ctx, pingTotalLimit)
	defer cancel()
	results := make([]LocationPing, len(targets))
	for i, target := range targets {
		results[i] = LocationPing{
			Code:        strings.ToUpper(target.CountryCode),
			Name:        target.CountryName,
			City:        target.CityName,
			Server:      target.Addr,
			Recommended: target.IsRecommended(),
		}
	}
	var updateMu sync.Mutex
	var countMu sync.Mutex
	failed, answered := 0, false
	next := make(chan int)
	var wg sync.WaitGroup
	for range min(pingParallel, len(targets)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range next {
				if ctx.Err() != nil {
					results[i].Error = pingErrorText(context.DeadlineExceeded)
				} else if latency, err := run.Meter(ctx, targets[i]); err != nil {
					results[i].Error = pingErrorText(err)
				} else {
					results[i].PingMS = max(1, latency.Milliseconds())
				}
				if run.GiveUpAfter > 0 {
					countMu.Lock()
					if results[i].OK() {
						answered = true
					} else {
						failed++
					}
					if !answered && failed >= run.GiveUpAfter {
						cancel()
					}
					countMu.Unlock()
				}
				if run.OnUpdate != nil {
					updateMu.Lock()
					run.OnUpdate(results[i])
					updateMu.Unlock()
				}
			}
		}()
	}
	for i := range targets {
		select {
		case next <- i:
		case <-ctx.Done():
			// Mark the locations that never started, then report them too.
			results[i].Error = pingErrorText(context.DeadlineExceeded)
			if run.OnUpdate != nil {
				updateMu.Lock()
				run.OnUpdate(results[i])
				updateMu.Unlock()
			}
		}
	}
	close(next)
	wg.Wait()
	sortPings(results)
	return results
}

func sortPings(results []LocationPing) {
	sort.SliceStable(results, func(i, j int) bool {
		a, b := results[i], results[j]
		if a.OK() != b.OK() {
			return a.OK()
		}
		if a.OK() && a.PingMS != b.PingMS {
			return a.PingMS < b.PingMS
		}
		return a.Name < b.Name
	})
}

func pingErrorText(err error) string {
	var connectErr *proxyConnectHTTPError
	if errors.As(err, &connectErr) {
		switch connectErr.statusCode {
		case 403:
			return "not allowed for this account"
		case 401, 407:
			return "proxy pass rejected"
		}
		return fmt.Sprintf("refused (HTTP %d)", connectErr.statusCode)
	}
	var dnsErr *net.DNSError
	switch {
	case errors.As(err, &dnsErr):
		return "DNS lookup failed"
	case errors.Is(err, context.DeadlineExceeded) || isTimeout(err):
		return "timeout"
	}
	return "unreachable"
}

func isTimeout(err error) bool {
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

// FilterTargets keeps the targets whose country code is in codes.
func FilterTargets(targets []Candidate, codes []string) []Candidate {
	if len(codes) == 0 {
		return targets
	}
	wanted := make(map[string]bool, len(codes))
	for _, code := range codes {
		wanted[strings.ToUpper(strings.TrimSpace(code))] = true
	}
	var out []Candidate
	for _, target := range targets {
		if wanted[strings.ToUpper(target.CountryCode)] {
			out = append(out, target)
		}
	}
	return out
}

// MergePings replaces the measured locations in old and keeps the rest.
func MergePings(old, measured []LocationPing) []LocationPing {
	replaced := make(map[string]bool, len(measured))
	for _, p := range measured {
		replaced[p.Code] = true
	}
	merged := append([]LocationPing(nil), measured...)
	for _, p := range old {
		if !replaced[p.Code] {
			merged = append(merged, p)
		}
	}
	sortPings(merged)
	return merged
}

// FastestLocation picks the reachable location with the lowest latency,
// from every location in the server list, including those it marks locked.
// A location that failed the measurement is never picked.
func FastestLocation(results []LocationPing) (LocationPing, bool) {
	for _, r := range results {
		if r.OK() {
			return r, true
		}
	}
	return LocationPing{}, false
}
