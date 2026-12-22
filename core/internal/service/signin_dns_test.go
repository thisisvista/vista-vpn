package service

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/thisisvista/vista-vpn/core/internal/resolver"
)

// A sign-in whose DNS servers fail, with the system DNS off, says so.
func TestSignInSaysTheDNSFailed(t *testing.T) {
	r, err := resolver.New([]string{"udp://127.0.0.1:1"}, false)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, err = r.Lookup(ctx, "api.accounts.firefox.com")
	err = fmt.Errorf("login request: %w", err)
	if got := signInFailure(err).code; got != signInDNS {
		t.Fatalf("code %q, want %q", got, signInDNS)
	}
}
