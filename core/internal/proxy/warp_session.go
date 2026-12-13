package proxy

import (
	"context"
	"errors"
	"net"
	"time"
)

// warpSession opens TCP tunnels through the local Aether SOCKS5 endpoint.
// It never contacts Mozilla and has no pass or quota to renew.
type warpSession struct {
	dial UpstreamDialer
}

func (s warpSession) OpenTunnel(authority string) (net.Conn, error) {
	if s.dial == nil {
		return nil, &WarpError{Err: errors.New("WARP is not ready")}
	}
	ctx, cancel := context.WithTimeout(context.Background(), warpTunnelTimeout)
	defer cancel()
	conn, err := s.dial(ctx, "tcp", authority)
	if err != nil {
		return nil, &WarpError{Err: err}
	}
	return conn, nil
}

func (warpSession) Close() error { return nil }

var _ tunnelOpener = warpSession{}
var _ = time.Second
