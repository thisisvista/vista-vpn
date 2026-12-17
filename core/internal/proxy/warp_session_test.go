package proxy

import (
	"context"
	"errors"
	"net"
	"testing"
)

func TestWarpSessionOpensTCPThroughScopedDialer(t *testing.T) {
	server, client := net.Pipe()
	defer server.Close()
	var gotNetwork, gotAddress string
	session := warpSession{dial: func(ctx context.Context, network, address string) (net.Conn, error) {
		gotNetwork, gotAddress = network, address
		return client, nil
	}}
	conn, err := session.OpenTunnel("example.com:443")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if gotNetwork != "tcp" || gotAddress != "example.com:443" {
		t.Fatalf("dialed %s %s", gotNetwork, gotAddress)
	}
}

func TestWarpSessionWrapsDialFailureWithoutRebuildingMozillaSession(t *testing.T) {
	want := errors.New("gateway unavailable")
	session := warpSession{dial: func(context.Context, string, string) (net.Conn, error) {
		return nil, want
	}}
	_, err := session.OpenTunnel("example.com:443")
	var warpErr *WarpError
	if !errors.As(err, &warpErr) || !errors.Is(err, want) {
		t.Fatalf("expected wrapped WARP error, got %v", err)
	}
}

func TestWarpSessionRejectsMissingDialer(t *testing.T) {
	_, err := (warpSession{}).OpenTunnel("example.com:443")
	var warpErr *WarpError
	if !errors.As(err, &warpErr) {
		t.Fatalf("expected WARP-not-ready error, got %v", err)
	}
}
