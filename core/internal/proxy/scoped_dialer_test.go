package proxy

import (
	"context"
	"errors"
	"net"
	"net/url"
	"testing"
	"time"
)

func TestDialUpstreamWithUsesScopedDialer(t *testing.T) {
	called := false
	left, right := net.Pipe()
	defer left.Close()
	defer right.Close()

	got, err := dialUpstreamWith(context.Background(), "mozilla.example:443", func(_ context.Context, network, address string) (net.Conn, error) {
		called = true
		if network != "tcp" || address != "mozilla.example:443" {
			t.Fatalf("unexpected scoped dial target: %s %s", network, address)
		}
		return left, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !called {
		t.Fatal("scoped dialer was not called")
	}
	if got != left {
		t.Fatal("scoped dialer connection was not returned")
	}
}

func TestUpstreamHandshakeWithDialerUsesScopedRoute(t *testing.T) {
	left, right := net.Pipe()
	defer right.Close()
	called := false

	conn, watched, err := upstreamHandshakeWithDialer(
		context.Background(),
		"mozilla.example:443",
		"mozilla.example",
		func(_ context.Context, raw net.Conn, _ string) (net.Conn, error) { return raw, nil },
		func(_ context.Context, network, address string) (net.Conn, error) {
			called = true
			if network != "tcp" || address != "mozilla.example:443" {
				t.Fatalf("unexpected scoped dial target: %s %s", network, address)
			}
			return left, nil
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	if !called || conn == nil || watched == nil {
		t.Fatal("scoped route did not establish the upstream handshake")
	}
	_ = conn.Close()
}

func TestNewControllerRejectsHTTP3WithTCPOnlyScopedDialer(t *testing.T) {
	_, err := NewController(ControllerConfig{
		UseH3: true,
		DialUpstream: func(context.Context, string, string) (net.Conn, error) {
			return nil, errors.New("must not be called")
		},
	})
	if err == nil {
		t.Fatal("expected HTTP/3 to be rejected for a TCP-only scoped route")
	}
}

func TestDialUpstreamWithNilDialerPreservesExistingPath(t *testing.T) {
	// A literal loopback target exercises the existing resolver path without
	// requiring an external DNS lookup. The connection is expected to fail
	// quickly because nothing listens on this port.
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_, err := dialUpstreamWith(ctx, net.JoinHostPort("127.0.0.1", "1"), nil)
	if err == nil {
		t.Fatal("expected the existing direct path to report connection refused")
	}
}

var _ = url.URL{}
