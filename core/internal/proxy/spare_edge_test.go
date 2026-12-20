package proxy

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"strings"
	"sync"
	"testing"
)

func TestSpareEdgeCandidatePoolIsBounded(t *testing.T) {
	candidates := SpareEdgeCandidates()
	if len(candidates) != 213 {
		t.Fatalf("candidate count = %d, want 213", len(candidates))
	}
	if candidates[0] != netip.MustParseAddr("23.235.42.42") || candidates[len(candidates)-1] != netip.MustParseAddr("23.235.42.254") {
		t.Fatalf("unexpected candidate bounds: %s..%s", candidates[0], candidates[len(candidates)-1])
	}
}

func TestEdgeCandidatesExcludesResolvedServerAddresses(t *testing.T) {
	candidates := []netip.Addr{
		netip.MustParseAddr("23.235.42.42"),
		netip.MustParseAddr("23.235.42.43"),
		netip.MustParseAddr("23.235.42.44"),
	}
	got := EdgeCandidates(candidates, []netip.Addr{candidates[1]})
	if len(got) != 2 || got[0] != candidates[0] || got[1] != candidates[2] {
		t.Fatalf("unexpected filtered candidates: %v", got)
	}
}

func TestEdgeSampleIsBoundedAndUsesOnlyCandidates(t *testing.T) {
	candidates := SpareEdgeCandidates()
	got := EdgeSample(candidates, 32)
	if len(got) != 32 {
		t.Fatalf("sample count = %d, want 32", len(got))
	}
	allowed := make(map[netip.Addr]bool, len(candidates))
	for _, a := range candidates { allowed[a] = true }
	seen := make(map[netip.Addr]bool, len(got))
	for _, a := range got {
		if !allowed[a] || seen[a] { t.Fatalf("invalid or duplicate sample address: %s", a) }
		seen[a] = true
	}
}

func TestStalledSpareEdgeIsDeprioritizedAndClearedOnNetworkChange(t *testing.T) {
	host := "stalled-edge-test.fastly-masque.net"
	first := netip.MustParseAddr("23.235.42.141")
	recommendedEdgeHosts.Store(host, true)
	t.Cleanup(func() {
		recommendedEdgeHosts.Delete(host)
		workingSpareEdges.Delete(host)
		ownFailedSpareEdges.Delete(host)
		stalledSpareEdges.Delete(host + "|" + first.String())
		ForgetEdgeFailures()
		SetSpareEdges(nil)
	})
	workingSpareEdges.Store(host, first)
	stallEdge(host+":2499", first)
	if _, ok := workingSpareEdges.Load(host); ok {
		t.Fatal("stalled working edge was not removed")
	}
	if !edgeStalled(host, first) {
		t.Fatal("stalled edge was not remembered")
	}
	ForgetEdgeFailures()
	if edgeStalled(host, first) || ownEdgeFailedRecently(host) {
		t.Fatal("edge failure memory survived a network change")
	}
}

func TestOwnEdgeFailureIsRemembered(t *testing.T) {
	host := "own-edge-test.fastly-masque.net"
	recommendedEdgeHosts.Store(host, true)
	t.Cleanup(func() {
		recommendedEdgeHosts.Delete(host)
		ownFailedSpareEdges.Delete(host)
	})
	stallEdge(host+":2499", netip.Addr{})
	if !ownEdgeFailedRecently(host) {
		t.Fatal("failed own edge was not remembered")
	}
}


func TestSpareEdgeAttemptsUseTheActiveUpstreamDialer(t *testing.T) {
	host := "us.m1.fastly-masque.net"
	workingSpareEdges.Delete(host)
	t.Cleanup(func() {
		workingSpareEdges.Delete(host)
		ownFailedSpareEdges.Delete(host)
		stalledSpareEdges.Delete(host + "|23.235.42.4")
	})

	var mu sync.Mutex
	var attempted []string
	dialer := func(_ context.Context, network, address string) (net.Conn, error) {
		mu.Lock()
		attempted = append(attempted, address)
		mu.Unlock()
		if strings.Contains(address, host) {
			return nil, errors.New("own edge unavailable")
		}
		client, peer := net.Pipe()
		go peer.Close()
		return client, nil
	}
	shake := func(_ context.Context, conn net.Conn, _ string) (net.Conn, error) {
		return conn, nil
	}

	conn, raw, err := upstreamHandshakeWithSpares(context.Background(), host+":2499", host, shake, dialer)
	if err != nil {
		t.Fatalf("spare edge handshake failed: %v", err)
	}
	if raw != nil {
		defer raw.Close()
	} else if conn != nil {
		defer conn.Close()
	}

	mu.Lock()
	defer mu.Unlock()
	foundSpare := false
	for _, address := range attempted {
		if address == "23.235.42.4:2499" {
			foundSpare = true
		}
	}
	if !foundSpare {
		t.Fatalf("active dialer was not used for a spare edge; attempts=%v", attempted)
	}
}
