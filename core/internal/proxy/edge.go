package proxy

import (
	"encoding/binary"
	"fmt"
	"math/rand/v2"
	"net"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/thisisvista/vista-vpn/core/internal/logx"
	"github.com/thisisvista/vista-vpn/core/internal/resolver"
)

var (
	customEdge atomic.Pointer[netip.Prefix]
	recommendedEdgeHosts sync.Map
)

// ParseEdge accepts an empty value, a single IP, or a CIDR range.
func ParseEdge(spec string) (netip.Prefix, bool, error) {
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return netip.Prefix{}, false, nil
	}
	if strings.Contains(spec, "/") {
		p, err := netip.ParsePrefix(spec)
		if err != nil {
			return netip.Prefix{}, false, fmt.Errorf("%q is not an IP or CIDR range", spec)
		}
		return p.Masked(), true, nil
	}
	a, err := netip.ParseAddr(spec)
	if err != nil {
		return netip.Prefix{}, false, fmt.Errorf("%q is not an IP or CIDR range", spec)
	}
	return netip.PrefixFrom(a, a.BitLen()), true, nil
}

// SetEdge configures the custom edge for the recommended Mozilla location.
// The original hostname remains the TLS ServerName and certificate identity.
func SetEdge(spec string) error {
	p, ok, err := ParseEdge(spec)
	if err != nil {
		return err
	}
	if !ok {
		customEdge.Store(nil)
		logx.Info("custom Mozilla edge disabled")
		return nil
	}
	customEdge.Store(&p)
	logx.Info("custom edge configured for Mozilla's recommended location edge=%s", p)
	return nil
}

func noteRecommended(u *url.URL, recommended bool) {
	if u == nil || !recommended {
		return
	}
	recommendedEdgeHosts.Store(strings.ToLower(strings.TrimSuffix(u.Hostname(), ".")), true)
}

// customEdgeAddress substitutes only the TCP destination IP. It deliberately
// leaves non-recommended locations and user-configured upstream proxies alone.
func customEdgeAddress(address string) string {
	p := customEdge.Load()
	if p == nil {
		return address
	}
	host, port, err := net.SplitHostPort(address)
	if err != nil || resolver.UpstreamProxy() != "" {
		return address
	}
	if _, ok := recommendedEdgeHosts.Load(strings.ToLower(strings.TrimSuffix(host, "."))); !ok {
		return address
	}
	return net.JoinHostPort(pickCustomEdge(*p).String(), port)
}

func pickCustomEdge(p netip.Prefix) netip.Addr {
	base := p.Masked().Addr()
	hostBits := base.BitLen() - p.Bits()
	if hostBits <= 0 {
		return base
	}
	if base.Is4() {
		size := uint64(1) << hostBits
		offset := rand.Uint64() % size
		if size > 2 {
			offset = 1 + rand.Uint64()%(size-2)
		}
		b := base.As4()
		binary.BigEndian.PutUint32(b[:], binary.BigEndian.Uint32(b[:])+uint32(offset))
		return netip.AddrFrom4(b)
	}
	b := base.As16()
	if hostBits > 64 {
		hostBits = 64
	}
	mask := ^uint64(0)
	if hostBits < 64 {
		mask = (uint64(1) << hostBits) - 1
	}
	low := binary.BigEndian.Uint64(b[8:]) | (rand.Uint64() & mask)
	binary.BigEndian.PutUint64(b[8:], low)
	return netip.AddrFrom16(b)
}
