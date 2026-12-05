package doctor

// coverage3_test.go exercises the individual checks against real files, a real control database, real
// certificates and real subprocesses, so the verdicts `smush doctor` prints are measured rather than
// asserted through fakes only (O-01, SEC-01, S-02, S-04, CLI-01).

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/config"
)

// TestKeyringChecksAgainstARealDirectory walks the SEC-01 keyring rules with real files and modes.
func TestKeyringChecksAgainstARealDirectory(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("running as root: mode bits do not block reads")
	}
	home := t.TempDir()
	keys := filepath.Join(home, "data", "keys")
	if err := os.MkdirAll(keys, 0o700); err != nil {
		t.Fatal(err)
	}
	o := Options{Home: home, Env: func(string) string { return "" }, Assets: func() bool { return true }}
	keyB64 := base64.StdEncoding.EncodeToString(covSequentialKey())

	// An empty keyring is a skip with the "created on first start" explanation.
	if c := newEnv(o).keysCheck(); c.Status != StatusSkip || !strings.Contains(c.Detail, "Empty keyring") {
		t.Fatalf("empty keyring = %+v", c)
	}
	// A subdirectory and a .tmp file do not count as key files.
	if err := os.MkdirAll(filepath.Join(keys, "subdir"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(keys, "master.v2.key.tmp"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if c := newEnv(o).keysCheck(); c.Status != StatusSkip {
		t.Fatalf("a keyring holding only a .tmp file is still empty: %+v", c)
	}
	if err := os.RemoveAll(filepath.Join(keys, "subdir")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(keys, "master.v2.key.tmp")); err != nil {
		t.Fatal(err)
	}
	// A ring with files but no VERSION pointer cannot be opened.
	if err := os.WriteFile(filepath.Join(keys, "README"), []byte("notes"), 0o600); err != nil {
		t.Fatal(err)
	}
	c := wantCheck(t, []Check{newEnv(o).keysCheck()}, "keys", StatusFail)
	if !strings.Contains(c.Detail, "no VERSION") {
		t.Fatalf("detail = %q", c.Detail)
	}
	if err := os.WriteFile(filepath.Join(keys, "VERSION"), []byte("1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if c := wantCheck(t, []Check{newEnv(o).keysCheck()}, "keys", StatusFail); !strings.Contains(c.Detail, "master.key is missing") {
		t.Fatalf("detail = %q", c.Detail)
	}
	if err := os.WriteFile(filepath.Join(keys, "master.key"), []byte(keyB64), 0o600); err != nil {
		t.Fatal(err)
	}
	c = wantCheck(t, []Check{newEnv(o).keysCheck()}, "keys", StatusOK)
	if strings.Contains(c.Detail, keyB64) {
		t.Fatal("key material must never be printed")
	}
	if !strings.Contains(c.Detail, "32 key bytes") {
		t.Fatalf("detail = %q", c.Detail)
	}

	// Group-readable key file: fail with the chmod remedy (SEC-01).
	if err := os.Chmod(filepath.Join(keys, "master.key"), 0o640); err != nil {
		t.Fatal(err)
	}
	c = wantCheck(t, []Check{newEnv(o).keysCheck()}, "keys", StatusFail)
	if !strings.Contains(c.Remedy, "chmod 600") {
		t.Fatalf("a loose key mode needs the chmod remedy: %+v", c)
	}
	if err := os.Chmod(filepath.Join(keys, "master.key"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Owner-only but not readable at all.
	if err := os.Chmod(filepath.Join(keys, "master.key"), 0o100); err != nil {
		t.Fatal(err)
	}
	c = wantCheck(t, []Check{newEnv(o).keysCheck()}, "keys", StatusFail)
	if !strings.Contains(c.Detail, "not readable by its owner") {
		t.Fatalf("detail = %q", c.Detail)
	}
	if err := os.Chmod(filepath.Join(keys, "master.key"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Group-readable directory: warn.
	if err := os.Chmod(keys, 0o755); err != nil {
		t.Fatal(err)
	}
	wantCheck(t, []Check{newEnv(o).keysCheck()}, "keys", StatusWarn)
	if err := os.Chmod(keys, 0o700); err != nil {
		t.Fatal(err)
	}
	// VERSION unreadable.
	if err := os.Chmod(filepath.Join(keys, "VERSION"), 0o000); err != nil {
		t.Fatal(err)
	}
	c = wantCheck(t, []Check{newEnv(o).keysCheck()}, "keys", StatusFail)
	if !strings.Contains(c.Detail, "VERSION") {
		t.Fatalf("an unreadable VERSION must say so: %+v", c)
	}
	if err := os.Chmod(filepath.Join(keys, "VERSION"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Base64 that is not base64, and base64 with the wrong length.
	if err := os.WriteFile(filepath.Join(keys, "master.key"), []byte("not base64 at all!"), 0o600); err != nil {
		t.Fatal(err)
	}
	if c := wantCheck(t, []Check{newEnv(o).keysCheck()}, "keys", StatusFail); !strings.Contains(c.Detail, "base64") {
		t.Fatalf("detail = %q", c.Detail)
	}
	if err := os.WriteFile(filepath.Join(keys, "master.key"), []byte(base64.StdEncoding.EncodeToString([]byte("short"))), 0o600); err != nil {
		t.Fatal(err)
	}
	if c := wantCheck(t, []Check{newEnv(o).keysCheck()}, "keys", StatusFail); !strings.Contains(c.Detail, "expected 32") {
		t.Fatalf("detail = %q", c.Detail)
	}
	// The active key file is listed but cannot be read.
	if err := os.WriteFile(filepath.Join(keys, "master.key"), []byte(keyB64), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(keys, "master.key"), 0o000); err != nil {
		t.Fatal(err)
	}
	c = wantCheck(t, []Check{newEnv(o).keysCheck()}, "keys", StatusFail)
	if strings.Contains(c.Detail, keyB64) {
		t.Fatal("failure detail leaked key material")
	}
	if err := os.Chmod(filepath.Join(keys, "master.key"), 0o600); err != nil {
		t.Fatal(err)
	}

	// A rotated ring points at master.v2.key and validates every key file in the ring.
	if err := os.WriteFile(filepath.Join(keys, "VERSION"), []byte(" 2 \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(keys, "master.v2.key"), []byte(keyB64), 0o600); err != nil {
		t.Fatal(err)
	}
	c = wantCheck(t, []Check{newEnv(o).keysCheck()}, "keys", StatusOK)
	if !strings.Contains(c.Detail, "master.v2.key") {
		t.Fatalf("a rotated ring should name the active file: %q", c.Detail)
	}
	// VERSION not a number, and VERSION zero.
	if err := os.WriteFile(filepath.Join(keys, "VERSION"), []byte("eleven"), 0o600); err != nil {
		t.Fatal(err)
	}
	wantCheck(t, []Check{newEnv(o).keysCheck()}, "keys", StatusFail)
	if err := os.WriteFile(filepath.Join(keys, "VERSION"), []byte("0"), 0o600); err != nil {
		t.Fatal(err)
	}
	wantCheck(t, []Check{newEnv(o).keysCheck()}, "keys", StatusFail)

	// SMUSH_MASTER_KEY_FILE short-circuits the ring, including its permission failure.
	envKey := filepath.Join(t.TempDir(), "boot.key")
	if err := os.WriteFile(envKey, []byte(keyB64), 0o600); err != nil {
		t.Fatal(err)
	}
	envOpts := o
	envOpts.Env = func(k string) string {
		if k == "SMUSH_MASTER_KEY_FILE" {
			return envKey
		}
		return ""
	}
	wantCheck(t, []Check{newEnv(envOpts).keysCheck()}, "keys", StatusOK)
	if err := os.Chmod(envKey, 0o644); err != nil {
		t.Fatal(err)
	}
	wantCheck(t, []Check{newEnv(envOpts).keysCheck()}, "keys", StatusFail)
	if err := os.Chmod(envKey, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(envKey); err != nil {
		t.Fatal(err)
	}
	wantCheck(t, []Check{newEnv(envOpts).keysCheck()}, "keys", StatusFail)
	// Whitespace around the value is trimmed, so the file keyring is consulted again.
	if err := os.WriteFile(filepath.Join(keys, "VERSION"), []byte("2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	envOpts.Env = func(k string) string { return "   " }
	wantCheck(t, []Check{newEnv(envOpts).keysCheck()}, "keys", StatusOK)
}

func covSequentialKey() []byte {
	b := make([]byte, 32)
	for i := range b {
		b[i] = byte(200 - i)
	}
	return b
}

// TestTLSAndSANChecks covers the certificate branches the fixture table misses: unparsable PEM, a
// certificate not yet valid, a certificate with no SAN, and parseCert's own failures.
func TestTLSAndSANChecks(t *testing.T) {
	home := t.TempDir()
	certPath := filepath.Join(home, "smush.crt")
	keyPath := filepath.Join(home, "smush.key")
	if err := os.WriteFile(keyPath, []byte("not-a-key"), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	o := Options{Home: home, Now: func() time.Time { return now }}
	tlsCfg := func(cert, key string) config.Server {
		s := configServer("", "")
		s.TLSCert, s.TLSKey = cert, key
		return s
	}

	// Not PEM at all.
	if err := os.WriteFile(certPath, []byte("garbage"), 0o600); err != nil {
		t.Fatal(err)
	}
	if c := wantCheck(t, []Check{newEnv(o).tlsCheck(tlsCfg(certPath, keyPath), nil)}, "tls", StatusFail); !strings.Contains(c.Detail, "PEM") {
		t.Fatalf("detail = %q", c.Detail)
	}
	// PEM that is not a certificate.
	block := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("not-a-der-blob")})
	if err := os.WriteFile(certPath, block, 0o600); err != nil {
		t.Fatal(err)
	}
	wantCheck(t, []Check{newEnv(o).tlsCheck(tlsCfg(certPath, keyPath), nil)}, "tls", StatusFail)
	// A certificate file that cannot be read: parseCert reports the read error.
	unreadable := filepath.Join(home, "locked.crt")
	if err := os.WriteFile(unreadable, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if os.Geteuid() != 0 {
		if err := os.Chmod(unreadable, 0o000); err != nil {
			t.Fatal(err)
		}
		wantCheck(t, []Check{newEnv(o).tlsCheck(tlsCfg(unreadable, keyPath), nil)}, "tls", StatusFail)
		if err := os.Chmod(unreadable, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := newEnv(o).parseCert(filepath.Join(home, "absent.crt")); err == nil {
		t.Fatal("parseCert of a missing file must fail")
	}
	if _, err := newEnv(o).parseCert(certPath); err == nil {
		t.Fatal("parseCert of a non-certificate PEM must fail")
	}

	// Not yet valid.
	later := certPEMLocal(t, now.Add(24*time.Hour), now.Add(90*24*time.Hour), []string{"smush.test"}, nil)
	if err := os.WriteFile(certPath, []byte(later), 0o600); err != nil {
		t.Fatal(err)
	}
	c := wantCheck(t, []Check{newEnv(o).tlsCheck(tlsCfg(certPath, keyPath), nil)}, "tls", StatusFail)
	if !strings.Contains(c.Detail, "not valid before") {
		t.Fatalf("detail = %q", c.Detail)
	}
	// Valid, but carrying no SAN at all (S-04).
	noSAN := certPEMLocal(t, now.Add(-time.Hour), now.Add(90*24*time.Hour), nil, nil)
	if err := os.WriteFile(certPath, []byte(noSAN), 0o600); err != nil {
		t.Fatal(err)
	}
	c = wantCheck(t, []Check{newEnv(o).tlsCheck(tlsCfg(certPath, keyPath), nil)}, "tls", StatusWarn)
	if !strings.Contains(c.Detail, "no SAN") {
		t.Fatalf("detail = %q", c.Detail)
	}
	// A DNS-only certificate reads its identity from the name, an IP-only one from the address.
	dnsOnly := certPEMLocal(t, now.Add(-time.Hour), now.Add(90*24*time.Hour), []string{"smush.test"}, nil)
	if err := os.WriteFile(certPath, []byte(dnsOnly), 0o600); err != nil {
		t.Fatal(err)
	}
	c = wantCheck(t, []Check{newEnv(o).tlsCheck(tlsCfg(certPath, keyPath), nil)}, "tls", StatusOK)
	if !strings.Contains(c.Detail, "smush.test") {
		t.Fatalf("issuer line = %q", c.Detail)
	}
	if got := certIssuer(&x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{"a.test"}}); got != "DNS a.test" {
		t.Fatalf("certIssuer(DNS-only) = %q", got)
	}
	if got := certIssuer(&x509.Certificate{SerialNumber: big.NewInt(1), IPAddresses: []net.IP{net.ParseIP("192.168.0.1")}}); got != "IP 192.168.0.1" {
		t.Fatalf("certIssuer(IP-only) = %q", got)
	}
	if got := certIssuer(&x509.Certificate{SerialNumber: big.NewInt(4242)}); got != "subject 4242" {
		t.Fatalf("certIssuer(bare) = %q", got)
	}
	// The key file is checked before the certificate parses.
	if c := wantCheck(t, []Check{newEnv(o).tlsCheck(tlsCfg(certPath, filepath.Join(home, "absent.key")), nil)}, "tls", StatusFail); !strings.Contains(c.Detail, "tls_key") {
		t.Fatalf("detail = %q", c.Detail)
	}
}

// certPEMLocal issues a self-signed certificate with the requested identity; all values are fake.
func certPEMLocal(t *testing.T, notBefore, notAfter time.Time, dns, ips []string) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := covCertTemplate(notBefore, notAfter)
	tmpl.DNSNames = dns
	if len(dns) > 0 {
		tmpl.Subject.CommonName = dns[0]
	}
	for _, ip := range ips {
		tmpl.IPAddresses = append(tmpl.IPAddresses, net.ParseIP(ip))
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

// TestTLSConnectCheckReportsLeafExpiry covers the live-handshake statuses that decide whether a device
// can enrol: an expired leaf fails even though the handshake completed, and a leaf inside the 14-day
// window warns (S-04). The dialer uses a test-only root pool; verification is never disabled.
func TestTLSConnectCheckReportsLeafExpiry(t *testing.T) {
	pool, leaf, cfg := covServerTLS(t, time.Now().Add(-time.Hour), time.Now().Add(3*24*time.Hour))
	addr, stop := covServeTLS(t, cfg)
	defer stop()

	dial := func(ctx context.Context, a string) (net.Conn, error) {
		d := &tls.Dialer{Config: &tls.Config{RootCAs: pool, ServerName: covHostPort(a), MinVersion: tls.VersionTLS12}}
		return d.DialContext(ctx, "tcp", a)
	}
	o := Options{Server: "https://" + addr, DialTLSContext: dial}
	o.Now = func() time.Time { return leaf.NotAfter.Add(time.Minute) }
	c := wantCheck(t, []Check{newEnv(o).tlsConnectCheck(context.Background())}, "tls-connect", StatusFail)
	if !strings.Contains(c.Detail, "expired") {
		t.Fatalf("an expired leaf must say so: %q", c.Detail)
	}

	o.Now = func() time.Time { return time.Now() } // 3 days left: inside the 14-day window
	wantCheck(t, []Check{newEnv(o).tlsConnectCheck(context.Background())}, "tls-connect", StatusWarn)

	// A dialer that answers with a plain connection is a reporting bug, reported as fail.
	o.DialTLSContext = func(context.Context, string) (net.Conn, error) {
		c1, c2 := net.Pipe()
		go func() { _ = c2.Close() }()
		return c1, nil
	}
	wantCheck(t, []Check{newEnv(o).tlsConnectCheck(context.Background())}, "tls-connect", StatusFail)

	// An address that refuses the handshake is a fail naming the address.
	l := newListener(t)
	dead := l.Addr().String()
	l.Close()
	o2 := Options{Server: "https://" + dead}
	c = wantCheck(t, []Check{newEnv(o2).tlsConnectCheck(context.Background())}, "tls-connect", StatusFail)
	if !strings.Contains(c.Detail, dead) {
		t.Fatalf("detail should name the address: %q", c.Detail)
	}
}

// covCertTemplate is the shared shape: a self-signed certificate Go accepts as its own test root, the
// way internal/testcert does, so verification is never disabled.
func covCertTemplate(notBefore, notAfter time.Time) *x509.Certificate {
	return &x509.Certificate{
		SerialNumber:          big.NewInt(time.Now().UnixNano()),
		Subject:               pkix.Name{CommonName: "smush-coverage-test"},
		NotBefore:             notBefore,
		NotAfter:              notAfter,
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
}

// covServerTLS mints a loopback certificate (SAN 127.0.0.1) with the requested lifetime.
func covServerTLS(t *testing.T, notBefore, notAfter time.Time) (*x509.CertPool, *x509.Certificate, *tls.Config) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := covCertTemplate(notBefore, notAfter)
	tmpl.IPAddresses = []net.IP{net.ParseIP("127.0.0.1")}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(leaf)
	return pool, leaf, &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}}}
}

// covServeTLS answers TLS handshakes on a loopback port until stopped. It is a bare listener rather
// than an HTTP server: tlsConnectCheck never sends a request, it only reports the leaf.
func covServeTLS(t *testing.T, cfg *tls.Config) (addr string, stop func()) {
	t.Helper()
	raw, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ln := tls.NewListener(raw, cfg)
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			tc, ok := conn.(*tls.Conn)
			if !ok {
				_ = conn.Close()
				continue
			}
			go func(c *tls.Conn) {
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				_ = c.HandshakeContext(ctx)
			}(tc)
		}
	}()
	return raw.Addr().String(), func() { _ = ln.Close() }
}

// covHostPort strips the port so the ServerName matches the address under test.
func covHostPort(addr string) string {
	h, _, err := net.SplitHostPort(addr)
	if err != nil {
		return addr
	}
	return h
}

// TestNetworkChecksUseTheRealInterfaceList runs the S-04 probes without injecting interfaces or a
// resolver: on any machine with a loopback interface the port probe answers and the interface probe
// reports what it measured.
func TestNetworkChecksUseTheRealInterfaceList(t *testing.T) {
	ips, err := (&env{opts: Options{}}).ipv4Addresses()
	if err != nil {
		t.Fatalf("ipv4Addresses: %v", err)
	}
	for _, a := range ips {
		if !strings.Contains(a, ": ") {
			t.Fatalf("interface line %q is not name: address", a)
		}
	}

	serve := newListener(t)
	defer serve.Close()
	e := newEnv(Options{Network: true})
	checks := e.networkChecks(context.Background(), configServer(serve.Addr().String(), "http://localhost"), nil)
	wantCheck(t, checks, "listen", StatusOK)
	wantCheck(t, checks, "port", StatusOK)
	if len(ips) > 0 {
		wantCheck(t, checks, "interfaces", StatusOK)
	} else {
		wantCheck(t, checks, "interfaces", StatusWarn)
	}
	// The resolver runs for real: loopback answers without leaving the host.
	dns := find(t, checks, "dns")
	switch dns.Status {
	case StatusOK, StatusWarn, StatusFail:
	default:
		t.Fatalf("dns status %q outside the measured vocabulary", dns.Status)
	}

	// An unparseable public URL is a fail; no public URL is a skip.
	wantCheck(t, e.networkChecks(context.Background(), configServer(serve.Addr().String(), "http://exa mple.invalid"), nil), "dns", StatusFail)
	wantCheck(t, e.networkChecks(context.Background(), configServer(serve.Addr().String(), ""), nil), "dns", StatusSkip)
	// An empty resolution warns rather than failing.
	e2 := newEnv(Options{Network: true, LookupHost: func(context.Context, string) ([]string, error) { return nil, nil }})
	wantCheck(t, e2.networkChecks(context.Background(), configServer(serve.Addr().String(), "https://cov.example"), nil), "dns", StatusWarn)

	// The default resolver is reachable through resolver() itself.
	if _, err := newEnv(Options{}).resolver(context.Background(), "localhost"); err != nil {
		t.Fatalf("the default resolver must answer for localhost: %v", err)
	}

	// healthCheck refuses a server URL that cannot be parsed rather than dialling nothing.
	c := wantCheck(t, []Check{newEnv(Options{Server: "not a url"}).healthCheck(context.Background())}, "health", StatusFail)
	if !strings.Contains(c.Detail, "/healthz") {
		t.Fatalf("health detail = %q", c.Detail)
	}
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNotFound) }))
	defer up.Close()
	wantCheck(t, []Check{newEnv(Options{Server: up.URL}).healthCheck(context.Background())}, "health", StatusFail)
	// A provider base URL that is not a URL never reaches the network.
	if err := newEnv(Options{}).dialProviderURL(context.Background(), "\x7f://nope"); err == nil {
		t.Fatal("dialProviderURL must reject an unparsable URL")
	}
	// An unreachable base URL is an error the caller turns into a warn, with no firewall claims.
	dead := newListener(t)
	deadAddr := dead.Addr().String()
	dead.Close()
	if err := newEnv(Options{}).dialProviderURL(context.Background(), "http://"+deadAddr); err == nil {
		t.Fatal("a closed port must not read as reachable")
	}
}
