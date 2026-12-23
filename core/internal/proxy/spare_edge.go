package proxy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/netip"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/net/http2"

	"github.com/thisisvista/vista-vpn/core/internal/hellosplit"

	"github.com/thisisvista/vista-vpn/core/internal/logx"
	"github.com/thisisvista/vista-vpn/core/internal/resolver"
)

const (
	spareHostSuffix = ".fastly-masque.net"
	spareStagger = 1500 * time.Millisecond
	spareScanWorkers = 16
	EdgeScanTimeout = 3 * time.Second
	edgeDataTimeout = 4 * time.Second
	ownEdgeAvoid = 5 * time.Minute
	stalledEdgeAvoid = 10 * time.Minute
)

var (
	discoveredSpares atomic.Pointer[[]netip.Addr]
	workingSpareEdges sync.Map
	ownFailedSpareEdges sync.Map
	stalledSpareEdges sync.Map
	spareNeededCallback atomic.Pointer[func(exhausted bool)]
)

var defaultSpareEdges = []netip.Addr{
	netip.MustParseAddr("23.235.42.141"),
	netip.MustParseAddr("23.235.42.200"),
	netip.MustParseAddr("23.235.42.50"),
}
var lastResortSpareEdges = []netip.Addr{
	netip.MustParseAddr("23.235.42.1"),
	netip.MustParseAddr("23.235.42.7"),
}
var otherSpareEdges = map[string][]netip.Addr{
	"us.m1.fastly-masque.net": {netip.MustParseAddr("23.235.42.4")},
	"ca.m1.fastly-masque.net": {netip.MustParseAddr("23.235.42.5"), netip.MustParseAddr("23.235.42.13")},
}

// OnSpareEdgesNeeded registers the background discovery callback. It is
// called after the recommended server's own address fails; exhausted is
// true when its available spare addresses also fail.
func OnSpareEdgesNeeded(fn func(exhausted bool)) {
	if fn == nil {
		spareNeededCallback.Store(nil)
		return
	}
	spareNeededCallback.Store(&fn)
}

func notifySpareEdgesNeeded(exhausted bool) {
	if fn := spareNeededCallback.Load(); fn != nil {
		go (*fn)(exhausted)
	}
}

// SetSpareEdges replaces the discovered spare addresses for the current
// network. Empty clears the discovered list and restores built-in spares.
func SetSpareEdges(ips []string) {
	var parsed []netip.Addr
	seen := make(map[netip.Addr]bool)
	for _, raw := range ips {
		a, err := netip.ParseAddr(strings.TrimSpace(raw))
		if err == nil && !seen[a] {
			seen[a] = true
			parsed = append(parsed, a)
		}
	}
	for host := range recommendedEdgeHostsSnapshot() {
		workingSpareEdges.Delete(host)
	}
	if len(parsed) == 0 {
		discoveredSpares.Store(nil)
		return
	}
	discoveredSpares.Store(&parsed)
}

func recommendedEdgeHostsSnapshot() map[string]bool {
	out := make(map[string]bool)
	recommendedEdgeHosts.Range(func(key, _ any) bool {
		out[key.(string)] = true
		return true
	})
	return out
}

// sessionEdge is the spare address used by the session that is current now;
// invalid means the session connected to the server's own address.
func sessionEdge(proxyHost string) netip.Addr {
	host, _, err := net.SplitHostPort(proxyHost)
	if err != nil { return netip.Addr{} }
	if v, ok := workingSpareEdges.Load(strings.ToLower(host)); ok {
		return v.(netip.Addr)
	}
	return netip.Addr{}
}

// stallEdge records a path that completed TLS but failed before opening a
// tunnel. The next session tries another address before returning to it.
func stallEdge(proxyHost string, edge netip.Addr) {
	host, _, err := net.SplitHostPort(proxyHost)
	key := strings.ToLower(host)
	_, recommended := recommendedEdgeHosts.Load(key)
	if err != nil || !strings.HasSuffix(key, spareHostSuffix) ||
		resolver.UpstreamProxy() != "" || customEdge.Load() != nil && recommended {
		return
	}
	if !edge.IsValid() {
		ownFailedSpareEdges.Store(key, time.Now())
		logx.Info("Mozilla's own edge accepted TLS but did not carry a tunnel; trying spares first proxy=%s", proxyHost)
		return
	}
	stalledSpareEdges.Store(key+"|"+edge.String(), time.Now())
	if working, ok := workingSpareEdges.Load(key); ok && working.(netip.Addr) == edge {
		workingSpareEdges.Delete(key)
	}
	logx.Info("a spare edge accepted TLS but did not carry a tunnel; deprioritizing it proxy=%s edge=%s", proxyHost, edge)
}

func edgeStalled(host string, address netip.Addr) bool {
	v, ok := stalledSpareEdges.Load(strings.ToLower(host)+"|"+address.String())
	return ok && time.Since(v.(time.Time)) < stalledEdgeAvoid
}

func ownEdgeFailedRecently(host string) bool {
	v, ok := ownFailedSpareEdges.Load(strings.ToLower(host))
	return ok && time.Since(v.(time.Time)) < ownEdgeAvoid
}

func ForgetEdgeFailures() {
	workingSpareEdges.Clear()
	ownFailedSpareEdges.Clear()
	stalledSpareEdges.Clear()
}

func spareAddressesFor(host string) []netip.Addr {
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if !strings.HasSuffix(host, spareHostSuffix) || resolver.UpstreamProxy() != "" {
		return nil
	}
	var candidates []netip.Addr
	if _, recommended := recommendedEdgeHosts.Load(host); recommended {
		if customEdge.Load() != nil {
			return nil
		}
		if p := discoveredSpares.Load(); p != nil {
			// Keep each live connection's race bounded: the scan retains
			// eight fastest candidates, while a connection tries only three.
			for i, a := range *p {
				if i == 3 { break }
				candidates = append(candidates, a)
			}
		} else {
			candidates = append(candidates, defaultSpareEdges...)
		}
		candidates = append(candidates, lastResortSpareEdges...)
	} else {
		candidates = append(candidates, otherSpareEdges[host]...)
	}
	if len(candidates) == 0 {
		return nil
	}
	out := make([]netip.Addr, 0, len(candidates)+1)
	if v, ok := workingSpareEdges.Load(host); ok {
		out = append(out, v.(netip.Addr))
	}
	var stalled []netip.Addr
	for _, a := range candidates {
		found := false
		for _, prior := range out { if prior == a { found = true; break } }
		if found { continue }
		if edgeStalled(host, a) {
			stalled = append(stalled, a)
		} else {
			out = append(out, a)
		}
	}
	return append(out, stalled...)
}

type handshakeOutcome struct {
	address string
	conn net.Conn
	raw *watchedConn
	err error
}

// upstreamHandshakeWithSpares tries the original address and the server's
// vetted alternate Fastly addresses with a staggered race. Every attempt
// keeps the original hostname for SNI and certificate verification.
func upstreamHandshakeWithSpares(ctx context.Context, proxyHost, name string, shake func(context.Context, net.Conn, string) (net.Conn, error), dialer UpstreamDialer) (net.Conn, *watchedConn, error) {
	host, port, splitErr := net.SplitHostPort(proxyHost)
	if splitErr != nil {
		return upstreamHandshakeDirect(ctx, proxyHost, name, shake, dialer)
	}
	if resolver.UpstreamProxy() != "" {
		return upstreamHandshakeDirect(ctx, customEdgeAddress(proxyHost), name, shake, dialer)
	}
	spares := spareAddressesFor(host)
	if len(spares) == 0 {
		return upstreamHandshakeDirect(ctx, customEdgeAddress(proxyHost), name, shake, dialer)
	}
	ownAddress := customEdgeAddress(proxyHost)
	order := make([]string, 0, len(spares)+1)
	if ownEdgeFailedRecently(host) {
		// A recently stalled own address goes after the three primary spares,
		// but before the last-resort addresses.
		primary := min(3, len(spares))
		for _, a := range spares[:primary] {
			order = append(order, net.JoinHostPort(a.String(), port))
		}
		order = append(order, ownAddress)
		for _, a := range spares[primary:] {
			order = append(order, net.JoinHostPort(a.String(), port))
		}
	} else if v, ok := workingSpareEdges.Load(strings.ToLower(host)); ok {
		order = append(order, net.JoinHostPort(v.(netip.Addr).String(), port))
		order = append(order, ownAddress)
	} else {
		order = append(order, ownAddress)
	}
	for _, a := range spares {
		address := net.JoinHostPort(a.String(), port)
		found := false
		for _, prior := range order { if prior == address { found = true; break } }
		if !found { order = append(order, address) }
	}
	raceCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan handshakeOutcome, len(order))
	started, finished := 0, 0
	start := func() {
		address := order[started]
		started++
		go func() {
			// Use the same dynamic dialer for every candidate. In Direct mode
			// it stays outside the VPN; after Automatic switches to WARP, the
			// spare attempts follow that route instead of escaping it.
			conn, raw, err := upstreamHandshakeDirect(raceCtx, address, name, shake, dialer)
			done <- handshakeOutcome{address: address, conn: conn, raw: raw, err: err}
		}()
	}
	start()
	timer := time.NewTimer(spareStagger)
	defer timer.Stop()
	var ownErr, firstErr error
	ownAddressSeen := false
	for finished < started {
		select {
		case <-ctx.Done():
			cancel()
			return nil, nil, ctx.Err()
		case <-timer.C:
			if started < len(order) {
				start()
				timer.Reset(spareStagger)
			}
		case result := <-done:
			finished++
			if result.address == ownAddress {
				ownAddressSeen = true
				if result.err != nil {
					ownErr = result.err
					if _, recommended := recommendedEdgeHosts.Load(strings.ToLower(host)); recommended {
						notifySpareEdgesNeeded(false)
					}
				}
			}
			if result.err == nil {
				cancel()
				if result.address != ownAddress {
					if a, err := netip.ParseAddr(strings.Split(result.address, ":")[0]); err == nil {
						workingSpareEdges.Store(strings.ToLower(host), a)
						logx.Info("using a spare address for Mozilla's server proxy=%s edge=%s", proxyHost, a)
					}
				} else {
					workingSpareEdges.Delete(strings.ToLower(host))
					ownFailedSpareEdges.Delete(strings.ToLower(host))
				}
				go func(left int) {
					for i := 0; i < left; i++ {
						late := <-done
						if late.raw != nil { _ = late.raw.Close() } else if late.conn != nil { _ = late.conn.Close() }
					}
				}(started-finished)
				return result.conn, result.raw, nil
			}
			if firstErr == nil { firstErr = result.err }
			if started < len(order) && ctx.Err() == nil {
				start()
				timer.Reset(spareStagger)
			}
		}
	}
	if ownErr == nil && !ownAddressSeen { ownErr = firstErr }
	if _, recommended := recommendedEdgeHosts.Load(strings.ToLower(host)); recommended && ctx.Err() == nil {
		notifySpareEdgesNeeded(true)
	}
	if ownErr != nil { return nil, nil, ownErr }
	return nil, nil, firstErr
}

// upstreamHandshakeDirect performs one TCP and TLS attempt at address while
// retaining name as the authenticated TLS server name.
func upstreamHandshakeDirect(ctx context.Context, address, name string, shake func(context.Context, net.Conn, string) (net.Conn, error), dialer UpstreamDialer) (net.Conn, *watchedConn, error) {
	dialed, err := dialUpstreamWith(ctx, address, dialer)
	if err != nil { return nil, nil, err }
	raw := newWatchedConn(hellosplit.Wrap(dialed))
	conn, err := shake(ctx, raw, name)
	if err != nil {
		_ = raw.Close()
		if errors.Is(err, errProxyHTTP2Unavailable) || errors.Is(err, errProxyHTTP1Unavailable) { return nil, nil, err }
		return nil, nil, &upstreamHandshakeError{err}
	}
	return conn, raw, nil
}

// EdgeResult describes a candidate address that passed TLS and an
// unauthenticated HTTP/2 round trip.
type EdgeResult struct {
	IP string `json:"ip"`
	MS int64 `json:"ms,omitempty"`
	Error string `json:"error,omitempty"`
}

// EdgeCandidates removes addresses already used by the Mozilla server list.
func EdgeCandidates(candidates, excluded []netip.Addr) []netip.Addr {
	skip := make(map[netip.Addr]bool, len(excluded))
	for _, a := range excluded { skip[a] = true }
	out := make([]netip.Addr, 0, len(candidates))
	for _, a := range candidates { if !skip[a] { out = append(out, a) } }
	return out
}

// EdgeSample returns at most n candidates in random order.
func EdgeSample(candidates []netip.Addr, n int) []netip.Addr {
	out := append([]netip.Addr(nil), candidates...)
	rand.Shuffle(len(out), func(i,j int){ out[i],out[j]=out[j],out[i] })
	if n >= 0 && len(out) > n { out = out[:n] }
	return out
}

// SpareEdgeCandidates is the built-in Fastly pool used for recommended
// Mozilla server discovery. The range is intentionally bounded and excludes
// the server's own known addresses.
func SpareEdgeCandidates() []netip.Addr {
	out := make([]netip.Addr, 0, 213)
	for a := netip.MustParseAddr("23.235.42.42"); a.IsValid() && a.Compare(netip.MustParseAddr("23.235.42.254")) <= 0; a = a.Next() {
		out = append(out, a)
	}
	return out
}

// ScanEdges checks candidates using TLS with the real server name and then
// a no-credentials HTTP/2 request. Only addresses that return data are kept.
func ScanEdges(ctx context.Context, server string, candidates []netip.Addr, want int) []EdgeResult {
	host, port, err := net.SplitHostPort(server)
	if err != nil { return nil }
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	type result struct { item EdgeResult; err error }
	jobs := make(chan netip.Addr)
	done := make(chan result, len(candidates))
	var wg sync.WaitGroup
	worker := func() {
		defer wg.Done()
		for a := range jobs {
			started := time.Now()
			tryCtx, cancel := context.WithTimeout(ctx, EdgeScanTimeout)
			address := net.JoinHostPort(a.String(), port)
			conn, raw, err := upstreamHandshakeDirect(tryCtx, address, host, goHandshakeFor(alpnH2), nil)
			cancel()
			if err == nil {
				dataCtx, dataCancel := context.WithTimeout(ctx, edgeDataTimeout)
				err = probeSpareEdgeData(dataCtx, conn, host)
				dataCancel()
				if raw != nil { _ = raw.Close() } else { _ = conn.Close() }
			}
			item := EdgeResult{IP:a.String()}
			if err != nil { item.Error = logx.Err(err) } else { item.MS = max(time.Since(started).Milliseconds(), int64(1)) }
			done <- result{item:item,err:err}
		}
	}
	for i:=0;i<spareScanWorkers;i++ { wg.Add(1); go worker() }
	go func(){ defer close(jobs); for _,a:=range candidates { select { case jobs<-a: case <-ctx.Done(): return } } }()
	go func(){ wg.Wait(); close(done) }()
	var answered []EdgeResult
	for r:=range done {
		if r.err==nil && (want==0 || len(answered)<want) { answered=append(answered,r.item); if want>0 && len(answered)>=want { stop() } }
	}
	sort.Slice(answered,func(i,j int)bool{return answered[i].MS<answered[j].MS})
	return answered
}

func probeSpareEdgeData(ctx context.Context, conn net.Conn, host string) error {
	cc, err := (&http2.Transport{}).NewClientConn(conn)
	if err != nil { return err }
	defer cc.Close()
	req, err := http.NewRequestWithContext(ctx,http.MethodGet,"https://"+host+"/",nil)
	if err != nil { return err }
	resp, err := cc.RoundTrip(req)
	if err != nil { return fmt.Errorf("TLS succeeded but HTTP/2 data did not return: %w",err) }
	_, _ = io.Copy(io.Discard,io.LimitReader(resp.Body,64<<10))
	return resp.Body.Close()
}
