package warp

import (
	"context"
	"net"
	"strings"
	"time"
)

const (
	rememberedGatewayCheckWait = 3 * time.Second
	rememberedGatewayCheckMore = time.Second
)

// checkPreferredGateways verifies gateways saved for this network before
// handing them to Aether. Successful handshakes are ordered by response time;
// if none answer, Aether starts its own fresh scan instead of wasting time
// retrying a stale list.
func checkPreferredGateways(ctx context.Context, gateways []string, serverName string) []string {
	if len(gateways) == 0 || strings.TrimSpace(serverName) == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, rememberedGatewayCheckWait)
	defer cancel()

	type result struct {
		address string
		ok      bool
	}
	results := make(chan result, len(gateways))
	valid := make([]string, 0, len(gateways))
	seen := make(map[string]bool, len(gateways))
	for _, address := range gateways {
		address = strings.TrimSpace(address)
		host, port, err := net.SplitHostPort(address)
		if err != nil || net.ParseIP(host) == nil || port == "" || seen[address] {
			continue
		}
		seen[address] = true
		valid = append(valid, address)
	}
	for _, address := range valid {
		go func(gateway string) {
			err := probeAutomaticSNI(ctx, gateway, serverName)
			results <- result{address: gateway, ok: err == nil}
		}(address)
	}

	var answered []string
	var more <-chan time.Time
	received := 0
wait:
	for received < len(valid) {
		select {
		case <-ctx.Done():
			break wait
		case r := <-results:
			received++
			if r.ok {
				answered = append(answered, r.address)
				if more == nil {
					more = time.After(rememberedGatewayCheckMore)
				}
			}
		case <-more:
			break wait
		}
	}
	return answered
}
