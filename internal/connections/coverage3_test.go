package connections

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/testutil"
)

// SEC-02 / SEC-01 coverage for the broker's request chain: everything that must fail before a byte
// reaches the network, the header/secret handling on the way out, and the upstream-failure,
// truncation and redirect behaviour on the way back. The HTTP surface lives in coverage4_test.go.

// cov3Recorder is a thread-safe upstream: it counts requests and answers each one from a handler
// supplied per request.
type cov3Recorder struct {
	mu    sync.Mutex
	seen  []*http.Request
	hits  int
	srv   *httptest.Server
	serve func(w http.ResponseWriter, r *http.Request)
}

func cov3Upstream(t *testing.T, serve func(http.ResponseWriter, *http.Request)) *cov3Recorder {
	t.Helper()
	rec := &cov3Recorder{serve: serve}
	rec.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.mu.Lock()
		rec.hits++
		cp := r.Clone(r.Context())
		rec.seen = append(rec.seen, cp)
		rec.mu.Unlock()
		serve(w, r)
	}))
	t.Cleanup(rec.srv.Close)
	return rec
}

func (rec *cov3Recorder) origin() string { return rec.srv.URL }
func (rec *cov3Recorder) port() string   { return strings.TrimPrefix(rec.srv.URL, "http://") }
func (rec *cov3Recorder) count() int {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return rec.hits
}
func (rec *cov3Recorder) last() *http.Request {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if len(rec.seen) == 0 {
		return nil
	}
	return rec.seen[len(rec.seen)-1]
}

// cov3JSON answers with a JSON document.
func cov3JSON(t *testing.T, body string) *cov3Recorder {
	return cov3Upstream(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, body)
	})
}

// cov3DeadOrigin returns an http origin on 127.0.0.1 whose port is not listening, so an outbound
// attempt fails deterministically without any network or DNS.
func cov3DeadOrigin(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	origin := "http://" + ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	return origin
}

// cov3Grant registers a connection for srv pointing at 127.0.0.1 (loopback needs the explicit
// allowPrivate + allowedCidrs opt-in, exactly as a homelab admin would configure it).
func cov3Grant(t *testing.T, reg *Registry, alias, origin string, patch func(*Connection)) {
	t.Helper()
	c := grantConn(Connection{Alias: alias, Origin: origin, AllowPrivate: true, AllowedCIDRs: []string{"127.0.0.0/8"}})
	if patch != nil {
		patch(&c)
	}
	if _, err := reg.Upsert(context.Background(), c); err != nil {
		t.Fatalf("grant %s: %v", alias, err)
	}
}

func TestCov3BrokerWithoutConfiguration(t *testing.T) {
	ctx := context.Background()
	// A zero broker must refuse rather than reach for a default registry or an unauthenticated GET.
	_, err := (&Broker{}).Do(ctx, "app-1", "any", Request{})
	if errCode(err) != httpx.CodeInternal {
		t.Fatalf("unconfigured broker = %v, want INTERNAL", err)
	}
	if !strings.Contains(err.Error(), "not configured") {
		t.Fatalf("error = %v, want the configuration diagnosis", err)
	}
	// NewBroker fills in a logger so the metadata log never panics on a nil *slog.Logger.
	b := NewBroker(NewRegistry(testutil.DB(t), testutil.NewClock().Now), nil, nil)
	if b.Log == nil {
		t.Fatal("NewBroker left the logger nil")
	}
	if b.Client == nil {
		t.Fatal("NewBroker left the http client nil")
	}
	// The unknown alias path still reports NOT_FOUND instead of an unauthenticated request.
	if _, err := b.Do(ctx, "app-1", "missing", Request{}); errCode(err) != httpx.CodeNotFound {
		t.Fatalf("unknown alias = %v, want NOT_FOUND", err)
	}
	// A connection granted to another app is denied before the network is touched.
	b2, reg := newTestBroker(t, nil)
	cov3Grant(t, reg, "other-app", "https://api.example.com", nil)
	if _, err := b2.Do(ctx, "app-9", "other-app", Request{}); errCode(err) != httpx.CodeDenied {
		t.Fatalf("ungranted app = %v, want DENIED", err)
	}
	// A method the connection does not list is denied before any name lookup happens.
	cov3Grant(t, reg, "get-only", "https://api.example.com", func(c *Connection) { c.Methods = []string{"GET"} })
	if _, err := b2.Do(ctx, "app-1", "get-only", Request{Method: "POST", Path: "/api/ping"}); errCode(err) != httpx.CodeDenied {
		t.Fatalf("method outside the allow-list = %v, want DENIED", err)
	}
	// An unset method defaults to GET: against a closed loopback port that is an UNAVAILABLE
	// outbound failure, never a policy denial pretending the request was refused locally.
	cov3Grant(t, reg, "dead", cov3DeadOrigin(t), nil)
	if _, err := b2.Do(ctx, "app-1", "dead", Request{Path: "/api/ping"}); errCode(err) != httpx.CodeUnavailable {
		t.Fatalf("default-method GET to a dead target = %v, want UNAVAILABLE", err)
	}
}

// TestCov3CheckPathPolicy pins every path refusal in SEC-02's "validate path traversal and encoded
// variants" clause, including the pre-decode and post-decode checks.
func TestCov3CheckPathPolicy(t *testing.T) {
	prefixes := []string{"/api"}
	for _, tc := range []struct {
		name, path, want string
	}{
		{"empty", "", "absolute"},
		{"relative", "api/ping", "absolute"},
		{"empty segment", "/api//ping", "empty segments"},
		{"backslash", `/api\a`, "backslash"},
		{"invalid utf8", "/api/\xff\xfe", "UTF-8"},
		{"too long", "/" + strings.Repeat("a", 4097), "too long"},
		{"encoded dot", "/api/%2e%2e/etc", "encoded traversal"},
		{"encoded upper dot", "/api/%2E%2E/etc", "encoded traversal"},
		{"encoded slash", "/api%2fetc%2fpasswd", "encoded traversal"},
		{"encoded backslash", "/api/%5cetc", "encoded traversal"},
		{"double encoding", "/api/%252e%252e", "encoded traversal"},
		{"raw traversal", "/api/../etc", "encoded traversal"},
		{"bad escape", "/api/%zz", "percent-encoding"},
		{"short escape", "/api/%4", "percent-encoding"},
		{"trailing percent", "/api/%", "percent-encoding"},
		{"control escape", "/api/%0a", "percent-encoding"},
		{"nul escape", "/api/%00", "encoded traversal"},
		{"decoded control", "/api/%1besc", "percent-encoding"},
		{"delete escape", "/api/%7f", "percent-encoding"},
		{"query in path", "/api/x?a=1", "traversal"},
		{"fragment in path", "/api/x#frag", "traversal"},
		{"outside prefix", "/other/ping", "outside the allowed prefixes"},
		{"prefix lookalike", "/apifoo", "outside the allowed prefixes"},
	} {
		_, err := checkPath(tc.path, prefixes)
		if err == nil {
			t.Fatalf("%s: checkPath(%q) succeeded, want DENIED", tc.name, tc.path)
		}
		if code := errCode(err); code != httpx.CodeDenied && code != httpx.CodeQuota {
			t.Fatalf("%s: checkPath(%q) = %v, want DENIED or QUOTA", tc.name, tc.path, err)
		}
		if !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: checkPath(%q) = %v, want it to mention %q", tc.name, tc.path, err, tc.want)
		}
	}
	// The comparison happens after cleaning, so a directory request matches its own prefix.
	if got, err := checkPath("/api/", []string{"/api"}); err != nil || got != "/api" {
		t.Fatalf("checkPath trailing slash = (%q, %v), want the cleaned path /api", got, err)
	}
	if got, err := checkPath("/api/ping", []string{"/api"}); err != nil || got != "/api/ping" {
		t.Fatalf("checkPath happy path = (%q, %v)", got, err)
	}
	// A path that must be cleaned is cleaned, not passed through verbatim.
	if got, err := checkPath("/api/./ping", []string{"/api"}); err != nil || got != "/api/ping" {
		t.Fatalf("checkPath dot segment = (%q, %v), want /api/ping", got, err)
	}
	// The prefix "/" allows any absolute path.
	if got, err := checkPath("/a/b", []string{"/"}); err != nil || got != "/a/b" {
		t.Fatalf(`checkPath("/a/b", ["/"]) = (%q, %v)`, got, err)
	}
	// The length limit is inclusive of the 4096-byte boundary.
	if _, err := checkPath("/"+strings.Repeat("a", 4095), []string{"/"}); err != nil {
		t.Fatalf("checkPath at the 4096-byte boundary = %v, want acceptance", err)
	}
}

// TestCov3PercentDecode pins the decoder used by the path policy, including both rejection reasons
// and the case-insensitive hex grammar.
func TestCov3PercentDecode(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"/plain", "/plain"},
		{"/%61bc", "/abc"},      // lower-case hex
		{"/%41%42", "/AB"},      // upper-case hex
		{"/%7e", "/~"},          // unreserved
		{"/caf%C3%A9", "/café"}, // valid multi-byte UTF-8
		{"/%30%31", "/01"},      // digits
		{"/%2d%5f%2e", "/-_."},  // punctuation stays decodable
	} {
		got, err := percentDecode(tc.in)
		if err != nil {
			t.Fatalf("percentDecode(%q): %v", tc.in, err)
		}
		if got != tc.want {
			t.Fatalf("percentDecode(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	for _, bad := range []string{"/a%", "/a%", "/%2", "/%zz", "/%0a", "/%7f", "/%1F", "/%41%"} {
		if _, err := percentDecode(bad); err == nil {
			t.Fatalf("percentDecode(%q) succeeded, want an error", bad)
		}
	}
}

// TestCov3ReadLimited pins the response size cap: the reader hands back at most max bytes plus the
// "more remained" flag, and a broken reader is an error rather than a short body.
func TestCov3ReadLimited(t *testing.T) {
	data, truncated, err := readLimited(strings.NewReader("hello"), 10)
	if err != nil || truncated || string(data) != "hello" {
		t.Fatalf("readLimited(short) = (%q, %v, %v)", data, truncated, err)
	}
	data, truncated, err = readLimited(strings.NewReader("hello world"), 5)
	if err != nil || !truncated || string(data) != "hello" {
		t.Fatalf("readLimited(long) = (%q, %v, %v)", data, truncated, err)
	}
	if _, truncated, err := readLimited(strings.NewReader(""), 0); err != nil || truncated {
		t.Fatalf("readLimited(empty, 0) = (%v, %v), want (false, nil)", truncated, err)
	}
	if _, _, err := readLimited(cov3BadReader{}, 10); err == nil {
		t.Fatal("readLimited accepted a failing reader")
	}
}

type cov3BadReader struct{}

func (cov3BadReader) Read([]byte) (int, error) { return 0, errors.New("cov3 reader failed") }

// TestCov3BrokerRequestArgumentPolicy pins the checks that run before any socket is opened: an app
// cannot pick a method the connection does not allow, smuggle a header, or name a broken query key.
func TestCov3BrokerRequestArgumentPolicy(t *testing.T) {
	b, reg := newTestBroker(t, &fakeResolver{value: []byte(fakeSecret)})
	ctx := context.Background()
	cov3Grant(t, reg, "test-api", "https://api.example.com", func(c *Connection) { c.MaxBytes = 64 })

	for _, tc := range []struct {
		name string
		req  Request
		code string
		want string
	}{
		{"unknown method", Request{Method: "TRACE", Path: "/api/ping"}, httpx.CodeDenied, "not allowed"},
		{"broken method", Request{Method: "G ET", Path: "/api/ping"}, httpx.CodeInvalidArgument, "invalid method"},
		{"bad query name", Request{Method: "GET", Path: "/api/ping", Query: map[string]string{"a b": "c"}}, httpx.CodeInvalidArgument, "query parameter name"},
		{"bad header name", Request{Method: "GET", Path: "/api/ping", Headers: map[string]string{"Bad Header": "x"}}, httpx.CodeInvalidArgument, "header name"},
		{"path outside prefix", Request{Method: "GET", Path: "/elsewhere"}, httpx.CodeDenied, "prefixes"},
		{"traversal", Request{Method: "GET", Path: "/api/%2e%2e/etc"}, httpx.CodeDenied, "traversal"},
	} {
		_, err := b.Do(ctx, "app-1", "test-api", tc.req)
		if errCode(err) != tc.code {
			t.Fatalf("%s: Do = %v, want %s", tc.name, err, tc.code)
		}
		if !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: error = %v, want it to mention %q", tc.name, err, tc.want)
		}
	}
	// The body cap is enforced locally (QUOTA) before the upstream sees anything.
	_, err := b.Do(ctx, "app-1", "test-api", Request{Method: "POST", Path: "/api/ping", Body: json.RawMessage(`"` + strings.Repeat("x", 200) + `"`)})
	if errCode(err) != httpx.CodeQuota {
		t.Fatalf("oversized body = %v, want QUOTA", err)
	}
	if !strings.Contains(err.Error(), "64") {
		t.Fatalf("error = %v, want it to name the configured cap", err)
	}
	// A body at the cap is forwarded, and an empty body sends no reader at all.
	up := cov3JSON(t, `{"ok":true}`)
	cov3Grant(t, reg, "capped", up.origin(), func(c *Connection) { c.MaxBytes = 64 })
	if _, err := b.Do(ctx, "app-1", "capped", Request{Method: "POST", Path: "/api/ping", Body: json.RawMessage(`"` + strings.Repeat("y", 62) + `"`)}); err != nil {
		t.Fatalf("body at the cap = %v, want it to be forwarded", err)
	}
	if up.count() != 1 {
		t.Fatalf("upstream saw %d requests, want 1", up.count())
	}
	if _, err := b.Do(ctx, "app-1", "capped", Request{Path: "/api/ping"}); err != nil {
		t.Fatalf("GET without a body = %v", err)
	}
	if r := up.last(); r == nil || r.Method != http.MethodGet {
		t.Fatalf("upstream saw %+v, want the defaulted GET", r)
	}
}

// TestCov3BrokerSecretHandling pins SEC-01 on the broker path: no plaintext resolution config is a
// server error, a resolution failure is surfaced, and a secret carrying control bytes can never
// become a header.
func TestCov3BrokerSecretHandling(t *testing.T) {
	ctx := context.Background()
	up := cov3JSON(t, `{"ok":true}`)
	withSecret := func(c *Connection) {
		c.SecretName = "api.token"
		c.Inject = Inject{Header: "Authorization", Format: "Bearer {secret}"}
	}

	// Secrets configured with no resolver.
	b, reg := newTestBroker(t, nil)
	cov3Grant(t, reg, "test-api", up.origin(), withSecret)
	_, err := b.Do(ctx, "app-1", "test-api", Request{Path: "/api/ping"})
	if errCode(err) != httpx.CodeInternal || !strings.Contains(err.Error(), "not configured") {
		t.Fatalf("missing resolver = %v, want INTERNAL configuration error", err)
	}
	if up.count() != 0 {
		t.Fatalf("the upstream was called %d times without a resolvable secret", up.count())
	}

	// Resolver failure is reported and the upstream is never called.
	b, reg = newTestBroker(t, &fakeResolver{err: errors.New("vault: secret deleted")})
	cov3Grant(t, reg, "test-api", up.origin(), withSecret)
	if _, err := b.Do(ctx, "app-1", "test-api", Request{Path: "/api/ping"}); err == nil {
		t.Fatal("a failed secret resolution was swallowed")
	} else if !strings.Contains(err.Error(), "vault") {
		t.Fatalf("resolver error = %v, want the underlying diagnosis", err)
	}
	if up.count() != 0 {
		t.Fatalf("the upstream was called %d times after a failed secret resolution", up.count())
	}

	// CRLF / NUL in the resolved value would be header injection.
	for _, v := range []string{"sekret\r\nX-Evil: 1", "sekret\nX-Evil: 1", "sekret\r", "sekret\x00"} {
		b, reg = newTestBroker(t, &fakeResolver{value: []byte(v)})
		cov3Grant(t, reg, "test-api", up.origin(), withSecret)
		_, err := b.Do(ctx, "app-1", "test-api", Request{Path: "/api/ping"})
		if errCode(err) != httpx.CodeInternal || !strings.Contains(err.Error(), "control characters") {
			t.Fatalf("secret %q = %v, want the control-character refusal", v, err)
		}
		if !strings.Contains(err.Error(), "api.token") {
			t.Fatalf("error = %v, want it to name the secret (not its value)", err)
		}
		if strings.Contains(err.Error(), "sekret") {
			t.Fatalf("error leaked the secret value: %v", err)
		}
	}
	if up.count() != 0 {
		t.Fatalf("the upstream was called %d times with refused secrets", up.count())
	}
}

// TestCov3BrokerForwardingRules pins the caller-header policy (SEC-02: remove user-supplied
// auth/host headers) and that only allow-listed response headers come back.
func TestCov3BrokerForwardingRules(t *testing.T) {
	up := cov3Upstream(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Set-Cookie", "session=should-not-travel")
		w.Header().Set("Etag", `"v1"`)
		w.Header().Set("X-Internal", "dropped from the response too")
		_, _ = io.WriteString(w, `{"ok":true}`)
	})

	b, reg := newTestBroker(t, &fakeResolver{value: []byte(fakeSecret)})
	cov3Grant(t, reg, "test-api", up.origin(), nil)
	resp, err := b.Do(context.Background(), "app-1", "test-api", Request{
		Path:  "/api/ping",
		Query: map[string]string{"q": "a b", "k": "~._-"},
		Headers: map[string]string{
			"Authorization":       "Bearer caller-supplied",
			"Cookie":              "session=caller",
			"Host":                "attacker.example",
			"Content-Type":        "application/json",
			"X-Forwarded-For":     "1.2.3.4",
			"X-Forwarded-Proto":   "https",
			"X-Forwarded-To":      "evil.example",
			"Proxy-Authorization": "Bearer nope",
			"Proxy-Trust":         "attacker-controlled",
			"Connection":          "close",
			"Accept":              "application/json",
			"If-None-Match":       `"v1"`,
			"X-Request-Id":        "req-1",
			"X-Random":            "not forwarded",
		},
	})
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	got := up.last()
	if got == nil {
		t.Fatal("the upstream was never called")
	}
	for _, h := range []string{"Authorization", "Cookie", "X-Forwarded-For", "X-Forwarded-Proto", "X-Forwarded-To", "Proxy-Authorization", "Proxy-Trust", "X-Random"} {
		if got.Header.Get(h) != "" {
			t.Fatalf("%s was forwarded upstream: %q", h, got.Header.Get(h))
		}
	}
	// Host is derived from the registered origin, never from the caller's Host header.
	if wantHost := strings.TrimPrefix(up.origin(), "http://"); got.Host != wantHost {
		t.Fatalf("Host = %q, want the registered origin host %q", got.Host, wantHost)
	}
	if got.Header.Get("Accept") != "application/json" || got.Header.Get("X-Request-Id") != "req-1" ||
		got.Header.Get("If-None-Match") != `"v1"` || got.Header.Get("Content-Type") != "application/json" {
		t.Fatalf("safe caller headers were dropped: %v", got.Header)
	}
	// Query values are percent-encoded, so an app cannot inject extra parameters or break out.
	if !strings.Contains(got.URL.RawQuery, "a+b") && !strings.Contains(got.URL.RawQuery, "a%20b") {
		t.Fatalf("RawQuery = %q, want the encoded space", got.URL.RawQuery)
	}
	if !strings.Contains(got.URL.RawQuery, "~._-") {
		t.Fatalf("RawQuery = %q, want the unreserved characters kept", got.URL.RawQuery)
	}
	// Only the allow-listed response headers reach the app.
	if _, ok := resp.Headers["Set-Cookie"]; ok {
		t.Fatalf("Set-Cookie reached the app: %+v", resp.Headers)
	}
	if _, ok := resp.Headers["X-Internal"]; ok {
		t.Fatalf("an internal response header reached the app: %+v", resp.Headers)
	}
	if resp.Headers["Etag"] != `"v1"` {
		t.Fatalf("Etag = %q, want it preserved: %+v", resp.Headers["Etag"], resp.Headers)
	}
}

// TestCov3BrokerUpstreamFailures pins how transport-level failures are translated for the caller: a
// broken target never looks like a policy denial and never leaks driver text.
func TestCov3BrokerUpstreamFailures(t *testing.T) {
	ctx := context.Background()
	b, reg := newTestBroker(t, &fakeResolver{value: []byte(fakeSecret)})

	// TLS handshake failure against a plain upstream: UNAVAILABLE, not a raw Go error.
	plain := cov3Upstream(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "hello")
	})
	cov3Grant(t, reg, "tls-mismatch", "https://"+plain.port(), nil)
	_, err := b.Do(ctx, "app-1", "tls-mismatch", Request{Path: "/api/ping"})
	if errCode(err) != httpx.CodeUnavailable {
		t.Fatalf("TLS mismatch = %v, want UNAVAILABLE", err)
	}
	if strings.Contains(err.Error(), "x509") || strings.Contains(err.Error(), "tls:") ||
		strings.Contains(err.Error(), "https://") {
		t.Fatalf("transport detail leaked to the caller: %v", err)
	}

	// A caller context that is already gone fails closed before the policy is even loaded.
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	cov3Grant(t, reg, "test-api", plain.origin(), nil)
	if _, err := b.Do(cancelled, "app-1", "test-api", Request{Path: "/api/ping"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled request = %v, want context.Canceled", err)
	}

	// Cancellation while the upstream is still thinking passes through unchanged as well, so a
	// device that hung up is never reported to the app as a target outage.
	slow := cov3Upstream(t, func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	})
	cov3Grant(t, reg, "slow", slow.origin(), nil)
	inFlight, cancelInFlight := context.WithCancel(ctx)
	go func() {
		time.Sleep(75 * time.Millisecond)
		cancelInFlight()
	}()
	_, err = b.Do(inFlight, "app-1", "slow", Request{Path: "/api/ping"})
	cancelInFlight()
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled mid-flight = %v, want context.Canceled", err)
	}
	if errCode(err) == httpx.CodeUnavailable {
		t.Fatalf("a cancelled request was reported as a target outage: %v", err)
	}

	// A body shorter than the declared Content-Length is a read failure, not a truncated success.
	short := cov3Upstream(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.Header().Set("Content-Length", "120")
		_, _ = io.WriteString(w, "truncated")
	})
	cov3Grant(t, reg, "short", short.origin(), nil)
	_, err = b.Do(ctx, "app-1", "short", Request{Path: "/api/ping"})
	if errCode(err) != httpx.CodeUnavailable {
		t.Fatalf("short body = %v, want UNAVAILABLE", err)
	}
	if !strings.Contains(err.Error(), "could not read response") {
		t.Fatalf("error = %v, want the read diagnosis", err)
	}

	// Malformed JSON under a JSON content type is refused rather than replayed to app code.
	bad := cov3Upstream(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = io.WriteString(w, "{not json")
	})
	cov3Grant(t, reg, "bad", bad.origin(), nil)
	if _, err := b.Do(ctx, "app-1", "bad", Request{Path: "/api/ping"}); errCode(err) != httpx.CodeUnavailable {
		t.Fatalf("malformed JSON = %v, want UNAVAILABLE", err)
	}
}

// TestCov3BrokerTruncationAndRedaction pins the size cap and the credential scrubbing on the way
// out: a truncated document that carried the secret is never handed back as text.
func TestCov3BrokerTruncationAndRedaction(t *testing.T) {
	ctx := context.Background()
	body := fakeSecret + " " + strings.Repeat("y", 400)
	up := cov3Upstream(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, body)
	})

	b, reg := newTestBroker(t, &fakeResolver{value: []byte(fakeSecret)})
	cov3Grant(t, reg, "test-api", up.origin(), func(c *Connection) {
		c.MaxBytes = 64
		c.SecretName = "api.token"
		c.Inject = Inject{Header: "Authorization", Format: "Bearer {secret}"}
	})
	resp, err := b.Do(ctx, "app-1", "test-api", Request{Path: "/api/ping"})
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	if !resp.Truncated {
		t.Fatal("a 400-byte body under a 64-byte cap was not reported as truncated")
	}
	if resp.BodyText != "[redacted]" {
		t.Fatalf("BodyText = %q, want [redacted] for a truncated body with a secret", resp.BodyText)
	}
	if len(resp.Body) != 0 {
		t.Fatalf("Body = %q, want a truncated document to be withheld as JSON", resp.Body)
	}

	// Without a secret the raw prefix is returned so the app can still see the beginning.
	b, reg = newTestBroker(t, &fakeResolver{value: nil})
	cov3Grant(t, reg, "plain-trunc", up.origin(), func(c *Connection) { c.MaxBytes = 64 })
	resp, err = b.Do(ctx, "app-1", "plain-trunc", Request{Path: "/api/ping"})
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	if !resp.Truncated || !strings.HasPrefix(resp.BodyText, fakeSecret) {
		t.Fatalf("resp = %+v, want the raw prefix of a truncated body", resp)
	}

	// A binary body is described, not spammed into the response.
	bin := cov3Upstream(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = io.WriteString(w, "\xff\xfe\x01binary")
	})
	b, reg = newTestBroker(t, &fakeResolver{value: nil})
	cov3Grant(t, reg, "binary", bin.origin(), nil)
	resp, err = b.Do(ctx, "app-1", "binary", Request{Path: "/api/ping"})
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	if !strings.Contains(resp.BodyText, "base64") {
		t.Fatalf("BodyText = %q, want the binary/base64 description", resp.BodyText)
	}
	if strings.Contains(resp.BodyText, "\xff") {
		t.Fatalf("raw invalid-UTF-8 bytes reached the caller: %q", resp.BodyText)
	}

	// A JSON content type with a +json suffix is recognised, and its body is returned verbatim.
	plus := cov3Upstream(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/vnd.acme+json")
		_, _ = io.WriteString(w, `{"ok":true}`)
	})
	b, reg = newTestBroker(t, &fakeResolver{value: nil})
	cov3Grant(t, reg, "plus", plus.origin(), nil)
	resp, err = b.Do(ctx, "app-1", "plus", Request{Path: "/api/ping"})
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	if string(resp.Body) != `{"ok":true}` || resp.BodyText != "" {
		t.Fatalf("resp = %+v, want the JSON document in Body", resp)
	}
}

// TestCov3BrokerRedirectFailsClosed pins SEC-02's "no redirect escape": the redirect status is
// reported and neither the Location nor the injected secret travels to the caller.
func TestCov3BrokerRedirectFailsClosed(t *testing.T) {
	up := cov3Upstream(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/moved" {
			w.Header().Set("Location", "http://169.254.169.254/latest/meta-data/")
			w.Header().Set("Content-Type", "text/plain")
			w.WriteHeader(http.StatusFound)
			return
		}
		_, _ = io.WriteString(w, "should not be reached")
	})

	b, reg := newTestBroker(t, &fakeResolver{value: []byte(fakeSecret)})
	cov3Grant(t, reg, "test-api", up.origin(), func(c *Connection) {
		c.SecretName = "api.token"
		c.Inject = Inject{Header: "Authorization", Format: "Bearer {secret}"}
	})
	resp, err := b.Do(context.Background(), "app-1", "test-api", Request{Path: "/api/moved"})
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	if resp.Status != http.StatusFound {
		t.Fatalf("status = %d, want the redirect status to be reported", resp.Status)
	}
	if _, ok := resp.Headers["Location"]; ok {
		t.Fatalf("Location was handed to the app: %+v", resp.Headers)
	}
	if strings.Contains(cov3Dump(resp), fakeSecret) || strings.Contains(cov3Dump(resp), "meta-data") {
		t.Fatalf("redirect target or secret leaked to the app: %s", cov3Dump(resp))
	}
	if up.count() != 1 {
		t.Fatalf("the broker followed the redirect: %d upstream requests", up.count())
	}
}

func cov3Dump(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
