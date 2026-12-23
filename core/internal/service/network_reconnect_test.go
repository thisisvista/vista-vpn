package service

import "testing"

func TestClaimNetworkReconnectDeduplicatesAndRejectsStaleGenerations(t *testing.T) {
	engine := &proxyEngine{}

	if claimNetworkReconnect(engine, 0) {
		t.Fatal("zero is not a network-change generation")
	}
	if !claimNetworkReconnect(engine, 1) {
		t.Fatal("first generation should be claimed")
	}
	if claimNetworkReconnect(engine, 1) {
		t.Fatal("same generation must not be scheduled twice")
	}
	if !claimNetworkReconnect(engine, 2) {
		t.Fatal("newer generation should be claimed")
	}
	if claimNetworkReconnect(engine, 1) {
		t.Fatal("an older delayed callback must not replace a newer generation")
	}
	if got := engine.networkReconnectChange.Load(); got != 2 {
		t.Fatalf("last claimed generation = %d, want 2", got)
	}
}
