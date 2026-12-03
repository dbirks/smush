package api

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/auth"
	"github.com/dbirks/smush/internal/config"
	"github.com/dbirks/smush/internal/httpx"
)

type remoteAddrConn struct {
	net.Conn
	remote net.Addr
}

func (c remoteAddrConn) RemoteAddr() net.Addr { return c.remote }

type remoteAddrListener struct {
	net.Listener
	remote net.Addr
}

func (l *remoteAddrListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return remoteAddrConn{Conn: conn, remote: l.remote}, nil
}

func writeSelfSignedCert(t *testing.T, dir string) (certPath, keyPath string, pool *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 62))
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "smush-test-tls"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageKeyEncipherment | x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		DNSNames:     []string{"localhost"},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})

	certPath = filepath.Join(dir, "server.crt")
	keyPath = filepath.Join(dir, "server.key")
	if err := os.WriteFile(certPath, certPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, keyPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	pool = x509.NewCertPool()
	if !pool.AppendCertsFromPEM(certPEM) {
		t.Fatal("failed to add self-signed cert to pool")
	}
	return certPath, keyPath, pool
}

func startRemoteFacade(t *testing.T, handler http.Handler, remoteIP string, tlsCfg *tls.Config) (baseURL string, closeFn func()) {
	t.Helper()
	rawLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ln := &remoteAddrListener{
		Listener: rawLn,
		remote:   &net.TCPAddr{IP: net.ParseIP(remoteIP), Port: 54321},
	}
	srv := &http.Server{Handler: handler, TLSConfig: tlsCfg}
	scheme := "http"
	if tlsCfg != nil {
		scheme = "https"
	}
	errCh := make(chan error, 1)
	go func() {
		var err error
		if tlsCfg != nil {
			err = srv.ServeTLS(ln, "", "")
		} else {
			err = srv.Serve(ln)
		}
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()
	return scheme + "://" + rawLn.Addr().String(), func() {
		_ = srv.Close()
		if err := <-errCh; err != nil {
			t.Fatalf("facade server error: %v", err)
		}
	}
}

// TestTLSRemoteAuthAndLockout verifies AC-02 server-side controls:
//   - Server.Run loads the configured TLS cert/key and advertises TLS + HSTS
//   - Remote client (non-loopback RemoteAddr, per auth.ClientIP/IsLoopback) over TLS:
//     unauthenticated API -> 401, valid login -> 200 with Secure cookie + CSRF,
//     repeated bad remote logins -> 429 QUOTA lockout (per IP and per username)
//   - Remote client over plain HTTP -> login refused (403 FORBIDDEN)
func TestTLSRemoteAuthAndLockout(t *testing.T) {
	paths := testPaths(t)
	certDir := t.TempDir()
	certPath, keyPath, pool := writeSelfSignedCert(t, certDir)

	listen := freePort(t)
	preview := freePort(t)
	ctx, cancel := context.WithCancel(context.Background())

	srv, err := New(ctx, Options{
		Paths: paths,
		Server: config.Server{
			Listen:        listen,
			PreviewListen: preview,
			TLSCert:       certPath,
			TLSKey:        keyPath,
			LogLevel:      "info",
		},
	})
	if err != nil {
		cancel()
		t.Fatal(err)
	}

	const adminPW = "fake-tls-passphrase-1234"
	bootTok, created, err := srv.Bootstrap(ctx)
	if err != nil || !created {
		cancel()
		_ = srv.Close()
		t.Fatalf("bootstrap: created=%v err=%v", created, err)
	}
	if _, err := srv.auth.RedeemBootstrap(ctx, bootTok, "tls-test"); err != nil {
		cancel()
		_ = srv.Close()
		t.Fatal(err)
	}
	if err := srv.auth.SetPassword(ctx, auth.AdminUsername, adminPW); err != nil {
		cancel()
		_ = srv.Close()
		t.Fatal(err)
	}

	runErr := make(chan error, 1)
	go func() {
		runErr <- srv.Run(ctx)
	}()
	defer func() {
		cancel()
		select {
		case err := <-runErr:
			if err != nil {
				t.Fatalf("server Run error: %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("server Run did not exit in time")
		}
	}()

	tlsClient := &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12},
		},
	}
	plainClient := &http.Client{Timeout: 5 * time.Second}

	// Wait for Server.Run's native HTTPS listener to come up.
	adminHTTPS := "https://" + listen
	deadline := time.Now().Add(5 * time.Second)
	for {
		resp, err := tlsClient.Get(adminHTTPS + "/healthz")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("TLS server did not become healthy at %s (last err: %v)", adminHTTPS, err)
		}
		time.Sleep(15 * time.Millisecond)
	}

	// Verify /api/v1/info reports tls=true and HSTS header on the TLS server.
	resp, err := tlsClient.Get(adminHTTPS + "/api/v1/info")
	if err != nil {
		t.Fatal(err)
	}
	var info struct {
		TLS bool `json:"tls"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&info); err != nil {
		resp.Body.Close()
		t.Fatal(err)
	}
	resp.Body.Close()
	if !info.TLS {
		t.Fatalf("expected info.tls=true")
	}
	if got := resp.Header.Get("Strict-Transport-Security"); !strings.Contains(got, "max-age=") {
		t.Fatalf("expected Strict-Transport-Security header on TLS response, got %q", got)
	}

	// Load the same TLS keypair for non-loopback remote-IP TLS facades.
	certPair, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil {
		t.Fatal(err)
	}
	srvTLS := &tls.Config{Certificates: []tls.Certificate{certPair}, MinVersion: tls.VersionTLS12}

	// Remote client 1 over TLS (RemoteAddr 203.0.113.42:54321) and plain HTTP.
	remoteTLS1, stopRemoteTLS1 := startRemoteFacade(t, srv.Handler(), "203.0.113.42", srvTLS)
	defer stopRemoteTLS1()
	remoteTLS2, stopRemoteTLS2 := startRemoteFacade(t, srv.Handler(), "198.51.100.77", srvTLS)
	defer stopRemoteTLS2()
	remoteHTTP, stopRemoteHTTP := startRemoteFacade(t, srv.Handler(), "203.0.113.42", nil)
	defer stopRemoteHTTP()

	doJSON := func(client *http.Client, baseURL, method, path, body string, cookie *http.Cookie, csrf string) (int, string, []*http.Cookie) {
		t.Helper()
		var r io.Reader
		if body != "" {
			r = strings.NewReader(body)
		}
		req, err := http.NewRequest(method, baseURL+"/api/v1"+path, r)
		if err != nil {
			t.Fatal(err)
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		if csrf != "" {
			req.Header.Set(auth.CSRFHeader, csrf)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		code := ""
		if resp.StatusCode >= 400 {
			var env struct {
				Error *httpx.Problem `json:"error"`
			}
			if json.Unmarshal(b, &env) == nil && env.Error != nil {
				code = env.Error.Code
			}
		}
		return resp.StatusCode, code, resp.Cookies()
	}

	// 1. Unauthenticated API over remote TLS -> 401 UNAUTHENTICATED.
	for _, p := range []string{"/doctor", "/apps", "/admin/secrets"} {
		st, code, _ := doJSON(tlsClient, remoteTLS1, http.MethodGet, p, "", nil, "")
		if st != http.StatusUnauthorized || code != httpx.CodeUnauthenticated {
			t.Fatalf("remote unauthenticated GET %s: status=%d code=%q", p, st, code)
		}
	}

	// 2. Plain-HTTP remote login is refused -> 403 FORBIDDEN.
	st, code, _ := doJSON(plainClient, remoteHTTP, http.MethodPost, "/auth/login",
		`{"username":"admin","password":"`+adminPW+`"}`, nil, "")
	if st != http.StatusForbidden || code != httpx.CodeForbidden {
		t.Fatalf("plain-HTTP remote login: status=%d code=%q, want 403 FORBIDDEN", st, code)
	}

	// Plain-HTTP remote unauthenticated API -> 401 UNAUTHENTICATED.
	st, code, _ = doJSON(plainClient, remoteHTTP, http.MethodGet, "/doctor", "", nil, "")
	if st != http.StatusUnauthorized || code != httpx.CodeUnauthenticated {
		t.Fatalf("plain-HTTP remote unauth /doctor: status=%d code=%q, want 401", st, code)
	}

	// 3. Valid admin login over remote TLS succeeds and sets Secure cookie + CSRF.
	req, err := http.NewRequest(http.MethodPost, remoteTLS1+"/api/v1/auth/login",
		strings.NewReader(`{"username":"admin","password":"`+adminPW+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	loginResp, err := tlsClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	loginBytes, _ := io.ReadAll(loginResp.Body)
	loginResp.Body.Close()
	if loginResp.StatusCode != http.StatusOK {
		t.Fatalf("remote TLS login: status=%d body=%s", loginResp.StatusCode, loginBytes)
	}
	var loginBody struct {
		CSRFToken string `json:"csrfToken"`
	}
	if err := json.Unmarshal(loginBytes, &loginBody); err != nil {
		t.Fatal(err)
	}
	var sessionCookie *http.Cookie
	for _, c := range loginResp.Cookies() {
		if c.Name == auth.SessionCookie {
			sessionCookie = c
		}
	}
	if sessionCookie == nil || !sessionCookie.Secure || !sessionCookie.HttpOnly || loginBody.CSRFToken == "" {
		t.Fatalf("invalid TLS login session cookie=%+v csrf=%q", sessionCookie, loginBody.CSRFToken)
	}

	// Authenticated remote TLS GET /auth/me -> 200, POST without CSRF -> 403, POST with CSRF -> 201.
	if st, _, _ := doJSON(tlsClient, remoteTLS1, http.MethodGet, "/auth/me", "", sessionCookie, ""); st != http.StatusOK {
		t.Fatalf("remote TLS /auth/me status=%d, want 200", st)
	}
	if st, code, _ := doJSON(tlsClient, remoteTLS1, http.MethodPost, "/admin/secrets",
		`{"name":"tls.test","value":"v"}`, sessionCookie, ""); st != http.StatusForbidden || code != httpx.CodeForbidden {
		t.Fatalf("remote TLS POST without CSRF: status=%d code=%q", st, code)
	}
	if st, _, _ := doJSON(tlsClient, remoteTLS1, http.MethodPost, "/admin/secrets",
		`{"name":"tls.test","value":"v"}`, sessionCookie, loginBody.CSRFToken); st != http.StatusCreated {
		t.Fatalf("remote TLS POST with CSRF: status=%d, want 201", st)
	}

	// 4. Repeated bad remote logins over TLS hit the 429 QUOTA lockout response.
	for i := 0; i < auth.MaxFailedLogins; i++ {
		st, code, _ := doJSON(tlsClient, remoteTLS1, http.MethodPost, "/auth/login",
			`{"username":"admin","password":"wrong-remote-password"}`, nil, "")
		if st != http.StatusUnauthorized || code != httpx.CodeUnauthenticated {
			t.Fatalf("bad login attempt %d: status=%d code=%q, want 401 UNAUTHENTICATED", i, st, code)
		}
	}

	// Even with the correct password, the locked-out remote IP receives 429 QUOTA.
	st, code, _ = doJSON(tlsClient, remoteTLS1, http.MethodPost, "/auth/login",
		`{"username":"admin","password":"`+adminPW+`"}`, nil, "")
	if st != http.StatusTooManyRequests || code != httpx.CodeQuota {
		t.Fatalf("locked-out remote IP login: status=%d code=%q, want 429 QUOTA", st, code)
	}

	// A different remote IP is also locked out for the same username (per-username + per-IP budget).
	st, code, _ = doJSON(tlsClient, remoteTLS2, http.MethodPost, "/auth/login",
		`{"username":"admin","password":"`+adminPW+`"}`, nil, "")
	if st != http.StatusTooManyRequests || code != httpx.CodeQuota {
		t.Fatalf("second remote IP during username lockout: status=%d code=%q, want 429 QUOTA", st, code)
	}
}
