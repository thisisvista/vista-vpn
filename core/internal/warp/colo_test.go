package warp

import "testing"

func TestColoOf(t *testing.T) {
	tests := []struct {
		code    string
		city    string
		country string
		ok      bool
	}{
		{"FRA", "Frankfurt", "DE", true},
		{"ams", "Amsterdam", "NL", true},
		{" ARN ", "Stockholm", "SE", true},
		{"IKA", "Tehran", "IR", true},
		{"unknown", "", "", false},
		{"", "", "", false},
	}
	for _, tt := range tests {
		got, ok := ColoOf(tt.code)
		if ok != tt.ok {
			t.Fatalf("ColoOf(%q) ok=%v, want %v", tt.code, ok, tt.ok)
		}
		if !ok {
			continue
		}
		if got.City != tt.city || got.Country != tt.country {
			t.Errorf("ColoOf(%q)=%+v, want city=%q country=%q", tt.code, got, tt.city, tt.country)
		}
	}
}
