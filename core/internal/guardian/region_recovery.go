package guardian

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"

	"github.com/thisisvista/vista-vpn/core/internal/controlplane"
)

var regionRecovery struct {
	sync.RWMutex
	retry func(*http.Request) (*http.Response, error)
}

// SetRegionRecovery supplies optional recovery after Guardian HTTP 451 or a
// safe-method transport failure. It does not replace the shared control-plane
// transport or its TLS profile. A nil response or failed retry preserves the
// original response or error.
func SetRegionRecovery(retry func(*http.Request) (*http.Response, error)) {
	regionRecovery.Lock()
	regionRecovery.retry = retry
	regionRecovery.Unlock()
}

func do(req *http.Request) (*http.Response, error) {
	if isRenewalTunnelRequest(req) {
		if resp, err, handled := controlplane.TryRenewalTunnel(req); handled {
			return resp, err
		}
	}
	regionRecovery.RLock()
	retry := regionRecovery.retry
	regionRecovery.RUnlock()

	tokenRoutes := controlplane.UsesDefaultTransport() && UsesTokenRoutes(req)
	var resp *http.Response
	var err error
	triedRelay := false
	if tokenRoutes {
		var shared tokenAttempt
		if retry != nil && req.Context().Err() == nil {
			shared = tokenAttempt{"shared-relay", func(r *http.Request) (*http.Response, error) {
				if errors.Is(r.Context().Err(), context.DeadlineExceeded) {
					r = recoverable(r)
				}
				if r.Context().Err() != nil {
					return nil, r.Context().Err()
				}
				triedRelay = true
				return retry(r)
			}}
		}
		resp, err = doTokenRoutes(req, shared)
		if err != nil || resp == nil || resp.StatusCode != http.StatusUnavailableForLegalReasons {
			return resp, err
		}
	} else {
		resp, err = controlplane.Do(req)
	}

	refused := err == nil && resp != nil && resp.StatusCode == http.StatusUnavailableForLegalReasons
	unreachable := err != nil && !errors.Is(err, context.Canceled)
	if !refused && !unreachable {
		return resp, err
	}

	// A doubled leading slash bypasses the CDN's regional edge rule while
	// preserving the Guardian origin and request semantics.
	if refused {
		if direct, ok := doubledPathRequest(req); ok {
			doubled, doubledErr := controlplane.Do(direct)
			if doubledErr == nil && doubled != nil {
				if doubled.StatusCode != http.StatusUnavailableForLegalReasons {
					resp.Body.Close()
					return doubled, nil
				}
				doubled.Body.Close()
			}
		}
	}

	if retry != nil && !triedRelay && (req.Method == http.MethodGet || req.Method == http.MethodHead) {
		if recovered, retryErr := retry(recoverable(req)); retryErr == nil && recovered != nil {
			if resp != nil {
				resp.Body.Close()
			}
			if tokenRoutes && recovered.StatusCode == http.StatusOK {
				recordTokenRoute(req, tokenRoutesCache.Load(), tokenRouteNetwork(), "shared-relay")
			}
			return recovered, nil
		}
	}
	return resp, err
}

// recoverable detaches an expired deadline so a bounded recovery route can
// make its own attempt. Explicit cancellation is handled before this point.
func recoverable(req *http.Request) *http.Request {
	if req.Context().Err() == nil {
		return req
	}
	return req.Clone(context.WithoutCancel(req.Context()))
}

// doWithTransport uses a request-scoped route without changing the global
// control-plane client or allowing recovery to escape that route.
func doWithTransport(req *http.Request, transport http.RoundTripper) (*http.Response, error) {
	if transport != nil {
		return controlplane.DoWithTransport(req, transport)
	}
	return do(req)
}

func regionRecoveryRetry() func(*http.Request) (*http.Response, error) {
	regionRecovery.RLock()
	defer regionRecovery.RUnlock()
	return regionRecovery.retry
}

// doubledPathRequest clones req with one more leading slash on its path. It
// returns false when the path is already doubled or the body cannot be
// replayed.
func doubledPathRequest(req *http.Request) (*http.Request, bool) {
	if req.URL == nil || !strings.HasPrefix(req.URL.Path, "/") || strings.HasPrefix(req.URL.Path, "//") {
		return nil, false
	}
	if req.Body != nil && req.GetBody == nil {
		return nil, false
	}
	out := req.Clone(req.Context())
	u := *req.URL
	u.Path = "/" + u.Path
	u.RawPath = ""
	out.URL = &u
	if req.GetBody != nil {
		body, err := req.GetBody()
		if err != nil {
			return nil, false
		}
		out.Body = body
	}
	return out, true
}


// isRenewalTunnelRequest limits session-borrowed requests to idempotent
// Guardian token reads and the explicit account activation POST.
func isRenewalTunnelRequest(req *http.Request) bool {
	if req == nil || req.URL == nil ||
		!strings.EqualFold(req.URL.Scheme, "https") ||
		!strings.EqualFold(req.URL.Host, strings.TrimPrefix(DefaultEndpoint, "https://")) {
		return false
	}
	switch {
	case req.URL.Path == "/api/v1/fpn/token" &&
		(req.Method == http.MethodGet || req.Method == http.MethodHead):
		return true
	case req.URL.Path == "/api/v1/fpn/activate" && req.Method == http.MethodPost:
		return true
	default:
		return false
	}
}
