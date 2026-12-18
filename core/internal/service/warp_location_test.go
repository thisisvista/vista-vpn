package service

import (
	"testing"

	"github.com/thisisvista/vista-vpn/core/internal/serverlist"
)

func TestWarpNearbyLocationPrefersCloudflareColoCountry(t *testing.T) {
	countries := []serverlist.Country{
		{Code: "NL", Name: "Netherlands", Cities: []serverlist.City{{Code: "AMS", Name: "Amsterdam", Servers: []serverlist.Server{{Hostname: "nl.example", Port: 443}}}}},
		{Code: "DE", Name: "Germany", Cities: []serverlist.City{{Code: "FRA", Name: "Frankfurt", Servers: []serverlist.Server{{Hostname: "de.example", Port: 443}}}}},
	}
	candidate, location, code, ok := warpNearbyLocation(countries, "FRA")
	if !ok {
		t.Fatal("expected a nearby Mozilla location")
	}
	if code != "DE" || candidate.CountryCode != "DE" || candidate.Addr != "de.example:443" {
		t.Fatalf("colo candidate = (%q, %+v), want Germany", code, candidate)
	}
	if len(location) != 1 || location[0].Addr != candidate.Addr {
		t.Fatalf("location candidates = %+v, want selected Germany location", location)
	}
}

func TestWarpNearbyLocationFallsBackWhenColoUnknownOrUnavailable(t *testing.T) {
	countries := []serverlist.Country{
		{Code: "NL", Name: "Netherlands", Cities: []serverlist.City{{Code: "AMS", Name: "Amsterdam", Servers: []serverlist.Server{{Hostname: "nl.example", Port: 443}}}}},
	}
	for _, colo := range []string{"unknown", "FRA"} {
		candidate, _, code, ok := warpNearbyLocation(countries, colo)
		if !ok || code != "NL" || candidate.CountryCode != "NL" {
			t.Fatalf("colo %q fallback = (%+v, %q, %v), want Netherlands", colo, candidate, code, ok)
		}
	}
}

func TestWarpNearbyLocationDoesNotInventLocation(t *testing.T) {
	candidate, location, code, ok := warpNearbyLocation(nil, "FRA")
	if ok || code != "" || candidate.Addr != "" || len(location) != 0 {
		t.Fatalf("empty server list returned a location: (%+v, %+v, %q, %v)", candidate, location, code, ok)
	}
}
