package connections

import (
	"context"
	"net/netip"
	"testing"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/testutil"
)

func TestNormaliseOrigin(t *testing.T) {
	cases := []struct {
		in, want string
		bad      bool
	}{
		{in: "HTTPS://API.Example.COM:443", want: "https://api.example.com"},
		{in: "https://api.example.com", want: "https://api.example.com"},
		{in: "http://api.example.com:8080", want: "http://api.example.com:8080"},
		{in: "hTTp://Example.com/", want: "http://example.com"},
		{in: "http://8.8.8.8", want: "http://8.8.8.8"},
		{in: "https://[2001:4860:4860::8888]", want: "https://[2001:4860:4860::8888]"},
		{in: "https://[2001:4860:4860::8888]:8443", want: "https://[2001:4860:4860::8888]:8443"},
		{in: "ftp://example.com", bad: true},           // only http/https
		{in: "https://example.com/path", bad: true},    // no path
		{in: "https://example.com?a=b", bad: true},     // no query
		{in: "https://user:pw@example.com", bad: true}, // no userinfo
		{in: "https://user@example.com", bad: true},    // no userinfo
		{in: "https://example.com:abc", bad: true},     // junk port
		{in: "https://[fe80::1%25eth0]", bad: true},    // no zone id
		{in: "https://exa mple.com", bad: true},        // spaces
		{in: `https://exa\mple.com`, bad: true},        // backslash
		{in: "", bad: true},                            // required
		{in: "not a url", bad: true},
		{in: "http://example.com", want: "http://example.com"},
	}
	for _, c := range cases {
		got, err := NormaliseOrigin(c.in)
		if c.bad {
			if err == nil {
				t.Errorf("NormaliseOrigin(%q) = %q, want error", c.in, got)
			}
			continue
		}
		if err != nil {
			t.Errorf("NormaliseOrigin(%q): %v", c.in, err)
			continue
		}
		if got != c.want {
			t.Errorf("NormaliseOrigin(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestRegistryUpsertGetListDelete(t *testing.T) {
	reg := NewRegistry(testutil.DB(t), testutil.NewClock().Now)
	ctx := context.Background()

	c := Connection{
		Alias:        "crm",
		Origin:       "HTTPS://CRM.Example.com:443",
		PathPrefixes: []string{"/v1"},
		Methods:      []string{"get", "post"},
		AppIDs:       []string{"app-1"},
		SecretName:   "crm.token",
		Inject:       Inject{Header: "Authorization", Format: "Bearer {secret}"},
	}
	saved, err := reg.Upsert(ctx, c)
	if err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	if saved.Origin != "https://crm.example.com" {
		t.Fatalf("origin = %q", saved.Origin)
	}
	if saved.ID == "" || saved.CreatedAt.IsZero() {
		t.Fatalf("saved = %+v", saved)
	}
	if saved.MaxBytes != defaultMaxBytes || saved.TimeoutMs != defaultTimeoutMs {
		t.Fatalf("defaults not applied: %+v", saved)
	}
	if saved.Methods[0] != "GET" {
		t.Fatalf("methods = %v", saved.Methods)
	}
	firstID := saved.ID

	// Re-upsert keeps id and createdAt, refreshes the policy.
	c.Origin = "https://crm.example.com"
	c.Methods = []string{"GET"}
	c.MaxBytes = 2048
	again, err := reg.Upsert(ctx, c)
	if err != nil {
		t.Fatalf("re-Upsert: %v", err)
	}
	if again.ID != firstID || !again.CreatedAt.Equal(saved.CreatedAt) {
		t.Fatalf("identity changed: %+v vs %+v", again, saved)
	}
	if again.MaxBytes != 2048 || len(again.Methods) != 1 {
		t.Fatalf("policy not updated: %+v", again)
	}

	got, err := reg.Get(ctx, "crm")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.SecretName != "crm.token" || got.Inject.Header != "Authorization" {
		t.Fatalf("injection rule lost: %+v", got)
	}
	list, err := reg.List(ctx)
	if err != nil || len(list) != 1 {
		t.Fatalf("List = %v (%v)", list, err)
	}

	// Invalid policies are refused.
	for _, bad := range []Connection{
		{Alias: "Bad Alias", Origin: "https://x.example", PathPrefixes: []string{"/a"}, Methods: []string{"GET"}},
		{Alias: "noPrefix", Origin: "https://x.example", Methods: []string{"GET"}},
		{Alias: "noMethods", Origin: "https://x.example", PathPrefixes: []string{"/a"}},
		{Alias: "badOrigin", Origin: "ftp://x.example", PathPrefixes: []string{"/a"}, Methods: []string{"GET"}},
		{Alias: "travPrefix", Origin: "https://x.example", PathPrefixes: []string{"/a/../b"}, Methods: []string{"GET"}},
		{Alias: "doubleSlash", Origin: "https://x.example", PathPrefixes: []string{"//a"}, Methods: []string{"GET"}},
		{Alias: "badMethod", Origin: "https://x.example", PathPrefixes: []string{"/a"}, Methods: []string{"GET G"}},
		{Alias: "badCidr", Origin: "https://x.example", PathPrefixes: []string{"/a"}, Methods: []string{"GET"}, AllowedCIDRs: []string{"10.0.0.0/33"}},
		{Alias: "secretNoInject", Origin: "https://x.example", PathPrefixes: []string{"/a"}, Methods: []string{"GET"}, SecretName: "s", Inject: Inject{Header: "Authorization"}},
		{Alias: "injectNoSecret", Origin: "https://x.example", PathPrefixes: []string{"/a"}, Methods: []string{"GET"}, Inject: Inject{Header: "X-Api-Key", Format: "{secret}"}},
	} {
		if _, err := reg.Upsert(ctx, bad); errCode(err) != httpx.CodeInvalidArgument {
			t.Errorf("Upsert(%+v) err = %v, want INVALID_ARGUMENT", bad.Alias, err)
		}
	}

	// ForApp shows only the safe view.
	if _, err := reg.Upsert(ctx, Connection{Alias: "weather", Origin: "https://wttr.in", PathPrefixes: []string{"/"}, Methods: []string{"GET"}, AppIDs: []string{"app-1", "app-2"}}); err != nil {
		t.Fatal(err)
	}
	safe, err := reg.ForApp(ctx, "app-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(safe) != 2 {
		t.Fatalf("ForApp = %+v", safe)
	}
	for _, sa := range safe {
		if sa.Alias == "" || len(sa.Methods) == 0 {
			t.Fatalf("safe alias incomplete: %+v", sa)
		}
	}
	if none, err := reg.ForApp(ctx, "app-3"); err != nil || len(none) != 0 {
		t.Fatalf("ForApp(app-3) = %+v (%v)", none, err)
	}

	if err := reg.Delete(ctx, "crm"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := reg.Get(ctx, "crm"); errCode(err) != httpx.CodeNotFound {
		t.Fatalf("Get after delete: %v", err)
	}
	if err := reg.Delete(ctx, "crm"); errCode(err) != httpx.CodeNotFound {
		t.Fatalf("Delete twice: %v", err)
	}
}

func TestCheckIPPolicy(t *testing.T) {
	cidrs := []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}
	v6loop := netip.MustParseAddr("::1")
	cidrCases := []struct {
		ip       string
		allowPri bool
		cidrs    []netip.Prefix
		ok       bool
	}{
		// Always denied.
		{ip: "169.254.169.254", allowPri: true, ok: false},
		{ip: "169.254.169.254", ok: false},
		{ip: "fd00:ec2::254", allowPri: true, cidrs: nil, ok: false},
		{ip: "169.254.1.1", allowPri: true, cidrs: []netip.Prefix{netip.MustParsePrefix("169.254.0.0/16")}, ok: false},
		{ip: "fe80::1", allowPri: true, ok: false},
		{ip: "0.0.0.0", allowPri: true, ok: false},
		{ip: "::", allowPri: true, ok: false},
		{ip: "224.0.0.1", allowPri: true, ok: false},
		{ip: "ff02::1", allowPri: true, ok: false},
		{ip: "2002:0a00:0001::1", allowPri: true, ok: false}, // 6to4 can embed a private literal
		// IPv4-mapped IPv6 is normalised before the decision.
		{ip: "::ffff:169.254.169.254", allowPri: true, ok: false},
		{ip: "::ffff:127.0.0.1", allowPri: true, cidrs: cidrs, ok: true},
		{ip: "::ffff:10.0.0.1", allowPri: false, ok: false},
		{ip: "::ffff:8.8.8.8", ok: true},
		// Loopback needs allowPrivate plus an explicit prefix.
		{ip: "127.0.0.1", allowPri: true, cidrs: cidrs, ok: true},
		{ip: "127.0.0.1", allowPri: true, ok: false},
		{ip: "127.0.0.1", ok: false},
		{ip: "::1", allowPri: true, cidrs: []netip.Prefix{netip.MustParsePrefix("::1/128")}, ok: true},
		// Private ranges need the opt-in, and honour the CIDR allowlist when present.
		{ip: "10.0.0.1", allowPri: false, ok: false},
		{ip: "10.0.0.1", allowPri: true, ok: true},
		{ip: "172.16.5.5", allowPri: true, ok: true},
		{ip: "192.168.1.9", allowPri: true, cidrs: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}, ok: false},
		{ip: "192.168.1.9", allowPri: true, cidrs: []netip.Prefix{netip.MustParsePrefix("192.168.0.0/16")}, ok: true},
		{ip: "100.64.0.7", allowPri: true, ok: true}, // CGNAT counts as non-public
		{ip: "100.64.0.7", ok: false},
		{ip: "fc00::1", allowPri: false, ok: false},
		{ip: "fc00::1", allowPri: true, ok: true},
		// Public addresses are allowed; an explicit allowlist narrows them too.
		{ip: "8.8.8.8", ok: true},
		{ip: "93.184.216.34", cidrs: cidrs, ok: false},
	}
	for _, c := range cidrCases {
		ip, err := netip.ParseAddr(c.ip)
		if err != nil {
			t.Fatal(err)
		}
		err = CheckIP(ip, c.allowPri, c.cidrs)
		if got := err == nil; got != c.ok {
			t.Errorf("CheckIP(%s, allowPrivate=%v, %v) = %v, want allowed=%v", c.ip, c.allowPri, c.cidrs, err, c.ok)
		}
		if err != nil && errCode(err) != httpx.CodeDenied {
			t.Errorf("CheckIP(%s) code = %v, want DENIED", c.ip, err)
		}
	}
	if err := CheckIP(v6loop.WithZone(""), true, cidrs); errCode(err) != httpx.CodeDenied {
		t.Errorf("::1 without a loopback prefix: %v", err)
	}
	if err := CheckIP(netip.Addr{}, true, nil); errCode(err) != httpx.CodeDenied {
		t.Errorf("invalid address: %v", err)
	}
}

func TestSafeTransportHasNoProxyInheritance(t *testing.T) {
	tr := SafeTransport(&Connection{AllowPrivate: true, AllowedCIDRs: []string{"127.0.0.0/8"}})
	if tr.Proxy != nil {
		t.Fatal("SafeTransport must not inherit proxy configuration")
	}
	if tr.DialContext == nil {
		t.Fatal("SafeTransport must install the checked dialer")
	}
}
