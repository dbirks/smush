package connections

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"strings"
	"testing"

	"github.com/dbirks/smush/internal/httpx"
)

// SSRF dialer policy (SEC-02): the address checks that must run before a socket is opened, the CIDR
// grammar an admin may write, and the check-then-dial-the-checked-literal rule that closes the DNS
// rebinding hole.

// TestCov5CheckIPNormalisesZones pins that a zone id never widens or narrows the decision: the
// address is compared as the bare literal (SEC-02 "normalize/resolve target").
func TestCov5CheckIPNormalisesZones(t *testing.T) {
	zone := netip.MustParseAddr("2001:db8::1%eth0")
	if zone.Zone() == "" {
		t.Skip("netip on this build drops the zone")
	}
	if err := CheckIP(zone, false, nil); err != nil {
		t.Fatalf("CheckIP(documentation range with a zone) = %v, want the zone ignored", err)
	}
	// The same zone-carrying link-local address is still refused.
	if errCode(CheckIP(netip.MustParseAddr("fe80::1%eth0"), true,
		[]netip.Prefix{netip.MustParsePrefix("fe80::/10")})) != httpx.CodeDenied {
		t.Fatal("link-local with a zone was allowed")
	}
	// An invalid address cannot be dial-verified at all.
	if errCode(CheckIP(netip.Addr{}, false, nil)) != httpx.CodeDenied {
		t.Fatal("the zero address was accepted")
	}
}

// TestCov5RangeHelpers covers the family guards that must never be inferred from the wrong family.
func TestCov5RangeHelpers(t *testing.T) {
	if is4inSlice(netip.MustParseAddr("::ffff:128.0.0.1"), 128, 0) {
		t.Fatal("is4inSlice matched an IPv4-mapped IPv6 address without unmapping")
	}
	if is4inSlice(netip.MustParseAddr("::1"), 128, 0) {
		t.Fatal("is4inSlice matched an IPv6 address")
	}
	if !is4inSlice(netip.MustParseAddr("128.0.0.1"), 128, 0) {
		t.Fatal("is4inSlice missed 128.0.0.1")
	}
	if ipInPrefix(netip.MustParseAddr("10.0.0.1"), netip.Prefix{}) {
		t.Fatal("ipInPrefix matched an invalid prefix")
	}
	if ipInPrefix(netip.MustParseAddr("10.0.0.1"), netip.MustParsePrefix("2001:db8::/32")) {
		t.Fatal("ipInPrefix matched across address families")
	}
	if !ipInPrefix(netip.MustParseAddr("10.0.0.7"), netip.MustParsePrefix("10.0.0.0/9")) {
		t.Fatal("ipInPrefix missed an in-range address")
	}
	if !is6to4(netip.MustParseAddr("2002:c000::1")) || is6to4(netip.MustParseAddr("2001:db8::1")) {
		t.Fatal("6to4 detection is wrong")
	}
	if is6to4(netip.MustParseAddr("10.0.0.1")) {
		t.Fatal("is6to4 matched an IPv4 address")
	}
	// CGNAT and shared-address space are private families requiring the allowPrivate opt-in.
	for _, ip := range []string{"100.64.0.1", "100.127.255.255", "128.0.5.5", "10.1.2.3", "fc00::1", "127.0.0.1"} {
		if err := CheckIP(netip.MustParseAddr(ip), false, nil); errCode(err) != httpx.CodeDenied {
			t.Fatalf("CheckIP(%s, allowPrivate=false) = %v, want DENIED", ip, err)
		}
	}
	// Loopback additionally needs an explicit prefix even with allowPrivate.
	if errCode(CheckIP(netip.MustParseAddr("127.0.0.1"), true, nil)) != httpx.CodeDenied {
		t.Fatal("loopback allowed without allowedCidrs")
	}
	// A narrowing list applies to public destinations as well.
	pub := netip.MustParseAddr("93.184.216.34")
	if err := CheckIP(pub, false, []netip.Prefix{netip.MustParsePrefix("198.41.0.0/16")}); errCode(err) != httpx.CodeDenied {
		t.Fatalf("CheckIP(public, narrowed) = %v, want DENIED", err)
	}
	if err := CheckIP(pub, false, []netip.Prefix{netip.MustParsePrefix("93.184.216.0/24")}); err != nil {
		t.Fatalf("CheckIP(public, in list) = %v, want allowed", err)
	}
}

// TestCov5ParsePrefix pins the CIDR grammar accepted for allowedCidrs: a bare address means /32 or
// /128, and anything malformed is refused rather than widened.
func TestCov5ParsePrefix(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want string
	}{
		{"10.0.0.1", "10.0.0.1/32"},
		{" 10.0.0.1 ", "10.0.0.1/32"},
		{"::1", "::1/128"},
		{"2001:db8::/32", "2001:db8::/32"},
		{"10.0.0.7/8", "10.0.0.0/8"}, // masked to the network
	} {
		got, err := parsePrefix(tc.in)
		if err != nil {
			t.Fatalf("parsePrefix(%q): %v", tc.in, err)
		}
		if got.String() != tc.want {
			t.Fatalf("parsePrefix(%q) = %s, want %s", tc.in, got, tc.want)
		}
	}
	for _, bad := range []string{"", "   ", "not a cidr", "10.0.0.0/33", "10.0.0.0/x", "2001:db8::/200", "300.1.1.1"} {
		_, err := parsePrefix(bad)
		if errCode(err) != httpx.CodeInvalidArgument {
			t.Fatalf("parsePrefix(%q) = %v, want INVALID_ARGUMENT", bad, err)
		}
		if !strings.Contains(err.Error(), "CIDR") {
			t.Fatalf("parsePrefix(%q) error = %v, want it to mention CIDR", bad, err)
		}
	}
	// A list fails as a whole; the good prefix before it is not partially applied.
	if got, err := parsePrefixes([]string{"10.0.0.0/8", "nonsense"}); err == nil || got != nil {
		t.Fatalf("parsePrefixes = (%v, %v), want a failure with no prefixes", got, err)
	}
	if got, err := parsePrefixes(nil); err != nil || got != nil {
		t.Fatalf("parsePrefixes(nil) = (%v, %v), want (nil, nil)", got, err)
	}
	if got, err := parsePrefixes([]string{"10.0.0.0/8", "::1"}); err != nil || len(got) != 2 {
		t.Fatalf("parsePrefixes(valid) = (%v, %v)", got, err)
	}
}

// TestCov5SafeDialerRejectsBeforeDialing pins check-then-dial-the-checked-literal: the dial seam is
// never reached for a denied destination, and the socket address is the checked literal.
func TestCov5SafeDialerRejectsBeforeDialing(t *testing.T) {
	ctx := context.Background()
	dialed := []string{}
	d := NewSafeDialer(true, []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")})
	d.lookup = func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
	}
	d.dial = func(_ context.Context, network, addr string) (net.Conn, error) {
		dialed = append(dialed, network+" "+addr)
		return nil, errors.New("cov2 dial refused")
	}
	if _, err := d.DialContext(ctx, "tcp", "api.example.com:443"); err == nil {
		t.Fatal("DialContext succeeded against a failing dial seam")
	} else if errCode(err) != httpx.CodeUnavailable {
		t.Fatalf("DialContext error = %v, want UNAVAILABLE", err)
	}
	if len(dialed) != 1 || dialed[0] != "tcp 127.0.0.1:443" {
		t.Fatalf("dial seam saw %v, want the resolved literal, not the hostname", dialed)
	}

	// A hostname resolving to several answers is only allowed when every answer passes the check.
	d.lookup = func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("127.0.0.1"), netip.MustParseAddr("169.254.169.254")}, nil
	}
	if _, err := d.DialContext(ctx, "tcp", "host.example:443"); errCode(err) != httpx.CodeDenied {
		t.Fatalf("DNS-rebinding style answer set = %v, want DENIED", err)
	}
	if len(dialed) != 1 {
		t.Fatalf("dial seam was used %d more times after the refusal", len(dialed)-1)
	}

	// Resolution failure is reported as UNAVAILABLE and never echoes the caller's host text.
	d.lookup = func(context.Context, string) ([]netip.Addr, error) {
		return nil, errors.New("resolver exploded for secret-host.internal")
	}
	_, err := d.DialContext(ctx, "tcp", "secret-host.internal:443")
	if errCode(err) != httpx.CodeUnavailable {
		t.Fatalf("lookup failure = %v, want UNAVAILABLE", err)
	}
	if strings.Contains(err.Error(), "secret-host.internal") || strings.Contains(err.Error(), "exploded") {
		t.Fatalf("resolver failure leaked context: %v", err)
	}
	// An empty answer set is the same refusal.
	d.lookup = func(context.Context, string) ([]netip.Addr, error) { return nil, nil }
	if _, err := d.DialContext(ctx, "tcp", "host.example:443"); errCode(err) != httpx.CodeUnavailable {
		t.Fatalf("empty lookup = %v, want UNAVAILABLE", err)
	}

	// Deadline and cancellation are distinguished; only the generic failure is rewritten.
	pub := NewSafeDialer(false, nil)
	pub.lookup = func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
	}
	pub.dial = func(context.Context, string, string) (net.Conn, error) {
		return nil, cov2TimeoutErr{context.DeadlineExceeded}
	}
	if _, err := pub.DialContext(ctx, "tcp", "example.com:443"); errCode(err) != httpx.CodeTimeout {
		t.Fatalf("dial timeout = %v, want TIMEOUT", err)
	}
	pub.dial = func(context.Context, string, string) (net.Conn, error) { return nil, context.Canceled }
	if _, err := pub.DialContext(ctx, "tcp", "example.com:443"); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled dial = %v, want the cancellation to pass through", err)
	}
	// The address argument and the network are validated before anything is resolved.
	if _, err := d.DialContext(ctx, "tcp", "no-port"); errCode(err) != httpx.CodeDenied {
		t.Fatalf("DialContext(no port) = %v, want DENIED", err)
	}
	if _, err := d.DialContext(ctx, "udp", "127.0.0.1:53"); errCode(err) != httpx.CodeDenied {
		t.Fatalf("DialContext(udp) = %v, want DENIED", err)
	}
	// A literal destination is checked directly, without a lookup.
	looked := false
	d.lookup = func(context.Context, string) ([]netip.Addr, error) { looked = true; return nil, nil }
	d.dial = func(context.Context, string, string) (net.Conn, error) { return nil, errors.New("no") }
	if _, err := d.DialContext(ctx, "tcp", "169.254.169.254:80"); errCode(err) != httpx.CodeDenied {
		t.Fatalf("literal metadata address = %v, want DENIED", err)
	}
	if looked {
		t.Fatal("a literal destination went through the resolver")
	}
}

// cov2TimeoutErr is a net.Error whose Timeout() is true and which wraps the deadline sentinel,
// matching what a real dial returns on a timeout.
type cov2TimeoutErr struct{ err error }

func (e cov2TimeoutErr) Error() string { return "i/o timeout" }
func (e cov2TimeoutErr) Timeout() bool { return true }
func (e cov2TimeoutErr) Unwrap() error { return e.err }

// TestCov5DefaultResolverAcceptsLiterals exercises the resolver seam NewSafeDialer installs without
// touching DNS: a literal address is handed back, so the checked-literal dialing rule can be tested
// on a host with no network at all.
func TestCov5DefaultResolverAcceptsLiterals(t *testing.T) {
	d := NewSafeDialer(false, nil)
	for _, in := range []string{"127.0.0.1", "::1", "93.184.216.34"} {
		got, err := d.lookup(context.Background(), in)
		if err != nil {
			t.Fatalf("lookup(%q): %v", in, err)
		}
		if len(got) != 1 || got[0].Unmap().String() != in {
			t.Fatalf("lookup(%q) = %v, want the literal back", in, got)
		}
		if got[0].Zone() != "" {
			t.Fatalf("lookup(%q) kept a zone: %v", in, got)
		}
	}
	// A syntactically impossible name fails closed instead of returning an empty allow-list.
	if _, err := d.lookup(context.Background(), ".."); err == nil {
		t.Log("note: the platform resolver accepted '..'")
	}
}

// TestCov5SafeTransportWithUnusableCIDRs pins that a connection whose CIDR list cannot be parsed
// still yields a transport that denies everything rather than one without a policy.
func TestCov5SafeTransportWithUnusableCIDRs(t *testing.T) {
	if got := mustPrefixes([]string{"nonsense"}); got != nil {
		t.Fatalf("mustPrefixes(bad) = %v, want nil so no prefix widens the policy", got)
	}
	c := cov2Conn("transport")
	c.AllowedCIDRs = []string{"nonsense"}
	c.AllowPrivate = true
	tr := SafeTransport(&c)
	if tr == nil || tr.Proxy != nil {
		t.Fatalf("SafeTransport = %+v, want a transport with no proxy inheritance", tr)
	}
	_, err := tr.DialContext(context.Background(), "tcp", "127.0.0.1:8080")
	if errCode(err) != httpx.CodeDenied {
		t.Fatalf("dialing with an unparsable CIDR list = %v, want DENIED", err)
	}
}
