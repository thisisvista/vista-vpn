package proxy

import (
	"context"
	"net"
	"slices"
	"testing"
	"time"
)

func TestUpstreamStepsFollowIPVersion(t *testing.T) {
	t.Cleanup(func() { SetUpstreamIPVersion("auto") })
	for version, want := range map[string][]string{
		"auto":       {stepIPv4, stepIPv6},
		"":           {stepIPv4, stepIPv6},
		"dual":       {stepBoth},
		"ipv6_first": {stepIPv6, stepIPv4},
		"ipv4":       {stepIPv4},
		"ipv6":       {stepIPv6},
	} {
		SetUpstreamIPVersion(version)
		if got := upstreamSteps(); !slices.Equal(got, want) {
			t.Errorf("%q: %v, want %v", version, got, want)
		}
	}
}

// The server listens on ::1 alone; the system resolver gives localhost's
// 127.0.0.1 and ::1. Every mode that lets IPv6 in reaches it (auto after
// IPv4 fails); IPv4 alone does not.
func TestDialUpstreamFollowsIPVersion(t *testing.T) {
	ln, err := net.Listen("tcp6", "[::1]:0")
	if err != nil {
		t.Skipf("no IPv6 loopback here: %v", err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	address := net.JoinHostPort("localhost", port)
	t.Cleanup(func() { SetUpstreamIPVersion("auto") })

	for version, wantOK := range map[string]bool{"auto": true, "dual": true, "ipv6_first": true, "ipv4": false, "ipv6": true} {
		SetUpstreamIPVersion(version)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		conn, err := dialUpstream(ctx, address)
		cancel()
		if (err == nil) != wantOK {
			t.Errorf("%s: dial = %v, want ok=%v", version, err, wantOK)
		}
		if conn != nil {
			if ip := conn.RemoteAddr().(*net.TCPAddr).IP; ip.To4() != nil {
				t.Errorf("%s: connected to %s, want ::1", version, ip)
			}
			conn.Close()
		}
	}
}

func TestStepErrorKeepsTheIPv4One(t *testing.T) {
	var e stepError
	e.note(stepIPv6, context.DeadlineExceeded)
	e.note(stepIPv4, net.ErrClosed)
	if e.err() != net.ErrClosed {
		t.Fatalf("err = %v, want the IPv4 one", e.err())
	}
}

// TestUpstreamRouteSwitchesDialerForNewConnections verifies that the shared
// route selector changes the dialer seen by every newly created TCP-based
// upstream connection, and can return to its configured initial route.
func TestUpstreamRouteSwitchesDialerForNewConnections(t *testing.T) {
	var directCalls, warpCalls int
	var peers []net.Conn
	makeDialer := func(calls *int) UpstreamDialer {
		return func(_ context.Context, network, address string) (net.Conn, error) {
			if network != "tcp" || address != "mozilla.example:443" {
				t.Fatalf("unexpected dial target: %s %s", network, address)
			}
			*calls = *calls + 1
			local, peer := net.Pipe()
			peers = append(peers, peer)
			return local, nil
		}
	}
	defer func() {
		for _, peer := range peers {
			_ = peer.Close()
		}
	}()

	direct := makeDialer(&directCalls)
	warp := makeDialer(&warpCalls)
	route := newUpstreamRoute(direct)
	dialer := UpstreamDialer(route.DialContext)

	conn, err := dialUpstreamWith(context.Background(), "mozilla.example:443", dialer)
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
	if directCalls != 1 || warpCalls != 0 {
		t.Fatalf("initial route calls: direct=%d WARP=%d", directCalls, warpCalls)
	}

	route.Set(warp)
	if !route.UsingScoped() {
		t.Fatal("expected scoped route to be active")
	}
	conn, err = dialUpstreamWith(context.Background(), "mozilla.example:443", dialer)
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
	if directCalls != 1 || warpCalls != 1 {
		t.Fatalf("fallback route calls: direct=%d WARP=%d", directCalls, warpCalls)
	}

	route.Reset()
	if !route.UsingScoped() {
		t.Fatal("expected reset to restore the configured initial dialer")
	}
	conn, err = dialUpstreamWith(context.Background(), "mozilla.example:443", dialer)
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.Close()
	if directCalls != 2 || warpCalls != 1 {
		t.Fatalf("restored route calls: direct=%d WARP=%d", directCalls, warpCalls)
	}
}
