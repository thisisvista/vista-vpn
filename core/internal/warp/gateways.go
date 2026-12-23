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
// every valid gateway that does not answer within the bounded check is
// returned as silent, including when none of the remembered gateways answer.
func checkPreferredGateways(ctx context.Context, gateways []string, serverName string) (answered, silent []string) {
	if len(gateways) == 0 || strings.TrimSpace(serverName) == "" {
		return nil, nil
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
			_, err := probeAutomaticSNI(ctx, gateway, serverName)
			results <- result{address: gateway, ok: err == nil}
		}(address)
	}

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
	// Match Arman's NetworkMemory.Checked: misses are recorded even when
	// every remembered gateway is silent, so stale endpoints age out.
	for _, address := range valid {
		if !containsGateway(answered, address) {
			silent = append(silent, address)
		}
	}
	return answered, silent
}

func containsGateway(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}
