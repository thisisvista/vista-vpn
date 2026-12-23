package warp

import (
	"context"
	"errors"
	"testing"
)

func TestChooseAutomaticSNIPrefersConfiguredOrder(t *testing.T) {
	old := probeAutomaticSNI
	defer func() { probeAutomaticSNI = old }()
	probeAutomaticSNI = func(_ context.Context, gateway, name string) (bool, error) {
		if gateway != "192.0.2.10:443" {
			t.Errorf("gateway = %q", gateway)
		}
		if name == "openai.com" || name == "grok.com" {
			return true, nil
		}
		return true, errors.New("blocked")
	}

	got, err := chooseAutomaticSNI(context.Background(), Options{Endpoint: "192.0.2.10:443"})
	if err != nil {
		t.Fatal(err)
	}
	if got != "openai.com" {
		t.Fatalf("selected SNI = %q, want first successful name openai.com", got)
	}
}

func TestChooseAutomaticSNIPrefersRememberedOperatorName(t *testing.T) {
	old := probeAutomaticSNI
	defer func() { probeAutomaticSNI = old }()
	probeAutomaticSNI = func(_ context.Context, _, name string) (bool, error) {
		if name == "nodejs.org" || name == "openai.com" { return true, nil }
		return true, errors.New("blocked")
	}
	got, err := chooseAutomaticSNI(context.Background(), Options{PreferredSNI: "nodejs.org"})
	if err != nil { t.Fatal(err) }
	if got != "nodejs.org" { t.Fatalf("selected SNI = %q, want remembered nodejs.org", got) }
}
func TestChooseAutomaticSNIFailsWhenEveryNameIsBlocked(t *testing.T) {
	old := probeAutomaticSNI
	defer func() { probeAutomaticSNI = old }()
	probeAutomaticSNI = func(context.Context, string, string) (bool, error) {
		return true, errors.New("blocked")
	}

	if got, err := chooseAutomaticSNI(context.Background(), Options{}); err == nil || got != "" {
		t.Fatalf("chooseAutomaticSNI() = %q, %v; want no name and an error", got, err)
	}
}

func TestChooseAutomaticSNIHonorsManualNameWithoutProbing(t *testing.T) {
	old := probeAutomaticSNI
	defer func() { probeAutomaticSNI = old }()
	probeAutomaticSNI = func(context.Context, string, string) (bool, error) {
		t.Fatal("manual SNI must not trigger automatic probes")
		return false, nil
	}

	got, err := chooseAutomaticSNI(context.Background(), Options{SNI: "custom.example"})
	if err != nil || got != "custom.example" {
		t.Fatalf("chooseAutomaticSNI() = %q, %v", got, err)
	}
}


func TestChooseAutomaticSNIUsesFirstCandidateWhenGatewayDoesNotAnswer(t *testing.T) {
	old := probeAutomaticSNI
	defer func() { probeAutomaticSNI = old }()
	probeAutomaticSNI = func(context.Context, string, string) (bool, error) {
		return false, errors.New("gateway unreachable")
	}
	got, err := chooseAutomaticSNI(context.Background(), Options{SNICandidates: []string{"manifest.example"}})
	if err != nil {
		t.Fatal(err)
	}
	if got != "manifest.example" {
		t.Fatalf("selected SNI = %q, want first manifest candidate when probe gateway is unreachable", got)
	}
}

func TestAutomaticSNIGatewaySelection(t *testing.T) {
	tests := []struct {
		name string
		opts Options
		want string
	}{
		{name: "default IPv4", want: "162.159.198.2:443"},
		{name: "IPv6", opts: Options{IP: "v6"}, want: "[2606:4700:103::2]:443"},
		{name: "manual endpoint", opts: Options{IP: "v6", Endpoint: "192.0.2.20:8443"}, want: "192.0.2.20:8443"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := automaticSNIGateway(tt.opts); got != tt.want {
				t.Fatalf("automaticSNIGateway() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestValidAutomaticSNIAllowsBuiltInHostnames(t *testing.T) {
	for _, name := range automaticSNINames {
		if !validAutomaticSNI(name) {
			t.Errorf("validAutomaticSNI(%q) = false", name)
		}
	}
	for _, name := range []string{
		"", "not a host", "https://example.com", "example.com:443",
		"example", ".example.com", "example.com.", "a..example.com",
		"-bad.example.com", "bad-.example.com", "bad_name.example.com",
	} {
		if validAutomaticSNI(name) {
			t.Errorf("validAutomaticSNI(%q) = true, want false", name)
		}
	}
}
