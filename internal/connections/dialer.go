package connections

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"github.com/dbirks/smush/internal/httpx"
)

// SSRF defence (SEC-02): the broker never lets the resolver pick where the socket connects.
// SafeTransport resolves the host itself, checks every returned address against the connection
// policy, and dials the checked address literal instead of the hostname again, so a DNS rebinding
// second answer cannot swap the target. Proxy inheritance is disabled: forwarding the request to an
// environment proxy would move the policy check out of this process.

// metadataAddrs are the cloud instance-metadata endpoints: refused whatever the policy says.
var metadataAddrs = []netip.Addr{
	netip.MustParseAddr("169.254.169.254"),
	netip.MustParseAddr("fd00:ec2::254"),
	netip.MustParseAddr("100.100.100.200"), // Alibaba Cloud metadata
}

var (
	cgnat    = netip.MustParsePrefix("100.64.0.0/10")
	linkLoc4 = netip.MustParsePrefix("169.254.0.0/16")
	linkLoc6 = netip.MustParsePrefix("fe80::/10")
)

// CheckIP reports whether ip may be dialed. allowPrivate/allowedCIDRs come from the connection
// record. Always denied: the cloud metadata endpoints, unspecified, link-local (169.254/16,
// fe80::/10), multicast, 6to4 and IPv4-mapped leftovers. Address families outside the public
// internet (RFC1918, ULA, CGNAT 100.64/10) and loopback need allowPrivate plus, when allowedCidrs
// is non-empty, membership of one of those prefixes; loopback always needs an explicit prefix.
// IPv4-mapped IPv6 addresses are normalised before every decision.
func CheckIP(ip netip.Addr, allowPrivate bool, allowedCIDRs []netip.Prefix) error {
	if !ip.IsValid() {
		return httpx.Errorf(httpx.CodeDenied, "invalid destination address")
	}
	ip = ip.Unmap() // normalise ::ffff:a.b.c.d before any range decision
	if ip.Zone() != "" {
		ip = ip.WithZone("")
	}
	for _, m := range metadataAddrs {
		if ip == m {
			return httpx.Errorf(httpx.CodeDenied, "cloud metadata endpoints are never reachable")
		}
	}
	switch {
	case ip.IsUnspecified():
		return httpx.Errorf(httpx.CodeDenied, "unspecified addresses are not reachable")
	case inAnyPrefix(ip, []netip.Prefix{linkLoc4, linkLoc6}):
		return httpx.Errorf(httpx.CodeDenied, "link-local addresses (including instance metadata) are never reachable")
	case ip.IsMulticast():
		return httpx.Errorf(httpx.CodeDenied, "multicast addresses are not reachable")
	case is6to4(ip):
		return httpx.Errorf(httpx.CodeDenied, "6to4 addresses are not reachable")
	}

	if isPrivateRange(ip) {
		if !allowPrivate {
			return httpx.Errorf(httpx.CodeDenied, "non-public addresses require allowPrivate on this connection")
		}
		if ip.IsLoopback() && len(allowedCIDRs) == 0 {
			return httpx.Errorf(httpx.CodeDenied, "loopback requires an explicit allowedCidrs entry")
		}
		if len(allowedCIDRs) == 0 || inAnyPrefix(ip, allowedCIDRs) {
			return nil
		}
		return httpx.Errorf(httpx.CodeDenied, "destination is outside the allowedCidrs of this connection")
	}
	// Public destination: an explicit allowedCidrs list still narrows it.
	if len(allowedCIDRs) > 0 && !inAnyPrefix(ip, allowedCIDRs) {
		return httpx.Errorf(httpx.CodeDenied, "destination is outside the allowedCidrs of this connection")
	}
	return nil
}

// isPrivateRange reports the families that need an admin opt-in: RFC1918, IPv6 ULA, CGNAT,
// shared-address space 128.0.0.0/16, and loopback.
func isPrivateRange(ip netip.Addr) bool {
	if ip.IsLoopback() {
		return true
	}
	if ip.Is4() {
		return ip.IsPrivate() || ipInPrefix(ip, cgnat) || is4inSlice(ip, 128, 0)
	}
	return ip.IsPrivate() // fc00::/7
}

func is6to4(ip netip.Addr) bool {
	if ip.Is4() {
		return false
	}
	b := ip.As16()
	return b[0] == 0x20 && b[1] == 0x02
}

func is4inSlice(ip netip.Addr, a, b byte) bool {
	if !ip.Is4() {
		return false
	}
	x := ip.As4()
	return x[0] == a && x[1] == b
}

// ipInPrefix matches an address against a prefix, ignoring family mismatch.
func ipInPrefix(ip netip.Addr, pfx netip.Prefix) bool {
	pfx = pfx.Masked()
	if !pfx.IsValid() {
		return false
	}
	if pfx.Addr().Is4() != ip.Is4() {
		return false
	}
	return pfx.Contains(ip)
}

func inAnyPrefix(ip netip.Addr, pfxs []netip.Prefix) bool {
	for _, p := range pfxs {
		if ipInPrefix(ip, p) {
			return true
		}
	}
	return false
}

// parsePrefix parses one CIDR; a bare address means /32 or /128.
func parsePrefix(s string) (netip.Prefix, error) {
	t := strings.TrimSpace(s)
	if t == "" {
		return netip.Prefix{}, httpx.Errorf(httpx.CodeInvalidArgument, "empty CIDR")
	}
	if !strings.Contains(t, "/") {
		ip, err := netip.ParseAddr(t)
		if err != nil {
			return netip.Prefix{}, httpx.Errorf(httpx.CodeInvalidArgument, "invalid CIDR %q", s)
		}
		return netip.PrefixFrom(ip, ip.BitLen()), nil
	}
	pfx, err := netip.ParsePrefix(t)
	if err != nil {
		return netip.Prefix{}, httpx.Errorf(httpx.CodeInvalidArgument, "invalid CIDR %q", s)
	}
	return pfx.Masked(), nil
}

func parsePrefixes(list []string) ([]netip.Prefix, error) {
	if len(list) == 0 {
		return nil, nil
	}
	out := make([]netip.Prefix, 0, len(list))
	for _, s := range list {
		p, err := parsePrefix(s)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

// SafeDialer resolves, checks and dials for one connection policy.
type SafeDialer struct {
	allowPrivate bool
	cidrs        []netip.Prefix
	lookup       func(ctx context.Context, host string) ([]netip.Addr, error)
	dial         func(ctx context.Context, network, addr string) (net.Conn, error)
}

// NewSafeDialer builds a dialer enforcing the given private-access policy.
func NewSafeDialer(allowPrivate bool, cidrs []netip.Prefix) *SafeDialer {
	return &SafeDialer{
		allowPrivate: allowPrivate,
		cidrs:        cidrs,
		lookup: func(ctx context.Context, host string) ([]netip.Addr, error) {
			addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
			if err != nil {
				return nil, err
			}
			out := make([]netip.Addr, 0, len(addrs))
			for _, a := range addrs {
				ip, ok := netip.AddrFromSlice(a.IP)
				if !ok {
					continue
				}
				out = append(out, ip.WithZone(""))
			}
			return out, nil
		},
		dial: (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
	}
}

// DialContext resolves host, checks every answer against policy, then dials the checked literal.
func (d *SafeDialer) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, httpx.Errorf(httpx.CodeDenied, "invalid dial address")
	}
	if !strings.HasPrefix(network, "tcp") {
		return nil, httpx.Errorf(httpx.CodeDenied, "only TCP destinations are supported")
	}
	var addrs []netip.Addr
	if ip, perr := netip.ParseAddr(strings.Trim(host, "[]")); perr == nil {
		addrs = []netip.Addr{ip.WithZone("")}
	} else {
		looked, lerr := d.lookup(ctx, host)
		if lerr != nil || len(looked) == 0 {
			// The resolver error is not echoed: it carries caller-controlled host text.
			return nil, httpx.Errorf(httpx.CodeUnavailable, "target host could not be resolved")
		}
		addrs = looked
	}
	for _, a := range addrs {
		if err := CheckIP(a, d.allowPrivate, d.cidrs); err != nil {
			return nil, err
		}
	}
	conn, derr := d.dial(ctx, network, net.JoinHostPort(addrs[0].String(), port))
	if derr != nil {
		switch {
		case errors.Is(derr, context.DeadlineExceeded):
			return nil, httpx.Errorf(httpx.CodeTimeout, "connecting to the target timed out")
		case errors.Is(derr, context.Canceled):
			return nil, derr
		default:
			return nil, httpx.Errorf(httpx.CodeUnavailable, "could not connect to the target")
		}
	}
	return conn, nil
}

// SafeTransport returns an http.Transport for one connection: policy-checked dialing and no proxy
// inheritance from the environment.
func SafeTransport(c *Connection) *http.Transport {
	d := NewSafeDialer(c.AllowPrivate, mustPrefixes(c.AllowedCIDRs))
	return &http.Transport{
		Proxy:                 nil,
		DialContext:           d.DialContext,
		ForceAttemptHTTP2:     false,
		MaxIdleConns:          8,
		IdleConnTimeout:       30 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: time.Second,
		// Keep compression off: with it on, Go would transparently gunzip and the response length
		// seen by the broker's limits would not match the wire. The broker pins Accept-Encoding:
		// identity and refuses any encoded response (RR47-001) so the scrub never sees compressed
		// bytes either way.
		DisableCompression: true,
	}
}

func mustPrefixes(list []string) []netip.Prefix {
	pfx, err := parsePrefixes(list)
	if err != nil {
		return nil
	}
	return pfx
}
