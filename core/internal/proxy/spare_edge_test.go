package proxy

import (
	"net/netip"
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
