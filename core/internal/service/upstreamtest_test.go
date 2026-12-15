package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/thisisvista/vista-vpn/core/internal/config"
)

func TestUpstreamTestRejectsUnsupportedSelectedProtocol(t *testing.T) {
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodConnect {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusMethodNotAllowed)
	}))
	defer proxy.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	address := strings.TrimPrefix(proxy.URL, "http://")
	got := testUpstream(ctx, config.Network{
		UpstreamProxyType: config.UpstreamSOCKS5,
		UpstreamProxy:     address,
	})
	if got.OK || got.Stage != "proxy" || got.Error != "proxy does not speak the selected protocol" {
		t.Fatalf("unexpected result for HTTP-only proxy selected as SOCKS5: %+v", got)
	}
	if len(got.Kinds) != 1 || got.Kinds[0] != config.UpstreamHTTP {
		t.Fatalf("detected protocols = %v, want only HTTP", got.Kinds)
	}
}
