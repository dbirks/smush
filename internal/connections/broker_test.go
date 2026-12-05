package connections

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/testutil"
)

func errCode(err error) string {
	if err == nil {
		return ""
	}
	if p, ok := err.(*httpx.Problem); ok {
		return p.Code
	}
	return "NON_PROBLEM:" + err.Error()
}

// renderedCode renders err through httpx.WriteError the way the API middleware does and returns the
// problem code a client would see. Since RR35-008 a Delete storage failure is a plain wrapped cause
// whose code is decided at render time, so error-path tests assert this instead of errCode. Any
// status other than 500 fails here: a broken database must not look like a client error.
func renderedCode(t *testing.T, err error) string {
	t.Helper()
	if err == nil {
		t.Fatal("expected a storage failure, got nil")
	}
	rec := httptest.NewRecorder()
	httpx.WriteError(rec, httptest.NewRequest(http.MethodDelete, "/admin/connections/x", nil), err)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500 for %v", rec.Code, err)
	}
	var body struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if e := json.Unmarshal(rec.Body.Bytes(), &body); e != nil {
		t.Fatalf("error body %s: %v", rec.Body.String(), e)
	}
	return body.Error.Code
}

const fakeSecret = "fake-token-do-not-log-4f3d"

type fakeResolver struct {
	mu    sync.Mutex
	calls []string
	value []byte
	err   error
}

func (f *fakeResolver) Resolve(_ context.Context, name string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, name)
	if f.err != nil {
		return nil, f.err
	}
	return f.value, nil
}

func (f *fakeResolver) called() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

// newTestBroker wires a registry on a temp DB and returns a helper that registers one connection.
func newTestBroker(t *testing.T, secrets SecretResolver) (*Broker, *Registry) {
	t.Helper()
	reg := NewRegistry(testutil.DB(t), testutil.NewClock().Now)
	log := slog.New(slog.NewTextHandler(&syncWriter{t: t}, nil))
	b := NewBroker(reg, secrets, log)
	return b, reg
}

type syncWriter struct{ t *testing.T }

func (w *syncWriter) Write(p []byte) (int, error) {
	w.t.Helper()
	return len(p), nil
}

func grantConn(overrides Connection) Connection {
	if overrides.Alias == "" {
		overrides.Alias = "test-api"
	}
	if overrides.PathPrefixes == nil {
		overrides.PathPrefixes = []string{"/api"}
	}
	if overrides.Methods == nil {
		overrides.Methods = []string{"GET", "POST", "PUT", "DELETE", "PATCH"}
	}
	if overrides.AppIDs == nil {
		overrides.AppIDs = []string{"app-1"}
	}
	return overrides
}

func TestBrokerRejectsTraversalAndBadPolicy(t *testing.T) {
	b, reg := newTestBroker(t, &fakeResolver{value: []byte(fakeSecret)})
	ctx := context.Background()
	if _, err := reg.Upsert(ctx, grantConn(Connection{Origin: "https://api.example.com", SecretName: "svc.token", Inject: Inject{Header: "Authorization", Format: "Bearer {secret}"}})); err != nil {
		t.Fatal(err)
	}

	traversal := []string{
		"/api/../admin", "/api?token=private", "/api#private", "/api%3Fsecret", "/api%23secret", "/api/\nsecret",
		"/api/%2e%2e/admin",
		"/api/%2E%2E/admin",
		`/api\..\admin`,
		"/api%2F..%2Fadmin",
		"/api/%2f..%2fadmin",
		"/api/..%2fadmin",
		"//evil.com/admin",
		"/api/./../../admin",
		"/api/.%2e/admin",
		"/admin",
		"api/data",
		"/apix/../admin",
	}
	for _, p := range traversal {
		_, err := b.Do(ctx, "app-1", "test-api", Request{Method: "GET", Path: p})
		if code := errCode(err); code != httpx.CodeDenied {
			t.Errorf("path %q: err = %v (%s), want DENIED", p, err, code)
		}
	}

	// Method and app grants are enforced before any dialing.
	if _, err := b.Do(ctx, "app-1", "test-api", Request{Method: "TRACE", Path: "/api/x"}); errCode(err) != httpx.CodeDenied {
		t.Errorf("unlisted method: %v", err)
	}
	if _, err := b.Do(ctx, "app-2", "test-api", Request{Method: "GET", Path: "/api/x"}); errCode(err) != httpx.CodeDenied {
		t.Errorf("ungranted app: %v", err)
	}
	if _, err := b.Do(ctx, "app-1", "test-api", Request{Method: "GET x", Path: "/api/x"}); errCode(err) != httpx.CodeInvalidArgument {
		t.Errorf("junk method: %v", err)
	}
	if _, err := b.Do(ctx, "app-1", "missing", Request{Method: "GET", Path: "/api/x"}); errCode(err) != httpx.CodeNotFound {
		t.Errorf("unknown alias: %v", err)
	}

	// Oversized request body is QUOTA, and the resolver was never consulted.
	big, _ := json.Marshal(map[string]string{"k": strings.Repeat("x", 4096)})
	conn := grantConn(Connection{Alias: "small", Origin: "https://api.example.com", MaxBytes: 128})
	if _, err := reg.Upsert(ctx, conn); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Do(ctx, "app-1", "small", Request{Method: "POST", Path: "/api/x", Body: big}); errCode(err) != httpx.CodeQuota {
		t.Errorf("oversized body: %v", err)
	}
	if _, err := reg.Upsert(ctx, grantConn(Connection{Alias: "nopath", Origin: "https://api.example.com", PathPrefixes: []string{"/"}})); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"", "/", "//", "/a//b", `/a\b`} {
		if _, err := b.Do(ctx, "app-1", "nopath", Request{Method: "GET", Path: p}); p != "/" && p != "" && errCode(err) != httpx.CodeDenied {
			t.Errorf("path %q: %v", p, err)
		}
	}
}

func TestBrokerSecretInjectedOnlyToConfiguredOrigin(t *testing.T) {
	var gotAuth, gotUserAuth, gotCookie, gotAccept, gotForwarded, gotBody string
	var gotMethod string
	var hits int
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		gotMethod = r.Method
		gotAuth = r.Header.Get("Authorization")
		gotUserAuth = r.Header.Get("X-Caller-Auth")
		gotCookie = r.Header.Get("Cookie")
		gotAccept = r.Header.Get("Accept")
		gotForwarded = r.Header.Get("X-Forwarded-For")
		gotBody = r.Header.Get("X-Evil")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer target.Close()

	secrets := &fakeResolver{value: []byte(fakeSecret)}
	b, reg := newTestBroker(t, secrets)
	ctx := context.Background()
	if _, err := reg.Upsert(ctx, grantConn(Connection{
		Origin:       target.URL,
		AllowPrivate: true,
		AllowedCIDRs: []string{"127.0.0.0/8"},
		SecretName:   "svc.token",
		Inject:       Inject{Header: "Authorization", Format: "Bearer {secret}"},
	})); err != nil {
		t.Fatal(err)
	}

	resp, err := b.Do(ctx, "app-1", "test-api", Request{
		Method:  "POST",
		Path:    "/api/items",
		Query:   map[string]string{"q": "hello world"},
		Headers: map[string]string{"Authorization": "Bearer caller-admin-token", "Cookie": "smush_session=admin", "X-Forwarded-For": "1.2.3.4", "Accept": "application/json", "X-Evil": "drop", "Content-Type": "application/json"},
		Body:    json.RawMessage(`{"a":1}`),
	})
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	if resp.Status != http.StatusOK || !json.Valid(resp.Body) {
		t.Fatalf("resp = %+v", resp)
	}
	if hits != 1 || gotMethod != "POST" {
		t.Fatalf("hits=%d method=%s", hits, gotMethod)
	}
	if gotAuth != "Bearer "+fakeSecret {
		t.Fatalf("injected Authorization = %q", gotAuth)
	}
	if gotUserAuth != "" || gotCookie != "" || gotForwarded != "" {
		t.Fatalf("caller headers leaked upstream: auth=%q cookie=%q forwarded=%q", gotUserAuth, gotCookie, gotForwarded)
	}
	if gotAccept != "application/json" {
		t.Fatalf("Accept not forwarded: %q", gotAccept)
	}

	// A redirect to another origin must not be followed: the second server never sees the secret.
	secondSawAuth := "unset"
	second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		secondSawAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte("second-server"))
	}))
	defer second.Close()
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, second.URL+"/leak", http.StatusFound)
	}))
	defer redirector.Close()

	if _, err := reg.Upsert(ctx, grantConn(Connection{
		Alias:        "redirect",
		Origin:       redirector.URL,
		AllowPrivate: true,
		AllowedCIDRs: []string{"127.0.0.0/8"},
		SecretName:   "svc.token",
		Inject:       Inject{Header: "Authorization", Format: "Bearer {secret}"},
	})); err != nil {
		t.Fatal(err)
	}
	resp, err = b.Do(ctx, "app-1", "redirect", Request{Method: "GET", Path: "/api/go"})
	if err != nil {
		t.Fatalf("redirect Do: %v", err)
	}
	if resp.Status != http.StatusFound {
		t.Fatalf("redirect status = %d", resp.Status)
	}
	if _, ok := resp.Headers["Location"]; ok {
		t.Fatal("redirect Location header must be withheld")
	}
	if secondSawAuth != "unset" {
		t.Fatalf("redirect was followed; second server saw Authorization %q", secondSawAuth)
	}

	// Denials never mention the secret.
	_, err = b.Do(ctx, "app-2", "test-api", Request{Method: "GET", Path: "/api/x"})
	if err == nil || strings.Contains(err.Error(), fakeSecret) {
		t.Fatalf("error leaked secret: %v", err)
	}
	if gotBody != "" {
		t.Fatalf("non-allowlisted caller header forwarded: %q", gotBody)
	}
}

func TestBrokerDialPolicyApplies(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "hello")
	}))
	defer target.Close()

	ctx := context.Background()
	b, reg := newTestBroker(t, nil)

	// Loopback without the opt-in is refused, even though the alias is granted.
	if _, err := reg.Upsert(ctx, grantConn(Connection{Origin: target.URL})); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Do(ctx, "app-1", "test-api", Request{Path: "/api/x"}); errCode(err) != httpx.CodeDenied {
		t.Fatalf("loopback without AllowPrivate: %v", err)
	}

	// With AllowPrivate but no explicit prefix, loopback is still refused.
	if _, err := reg.Upsert(ctx, grantConn(Connection{Alias: "loose", Origin: target.URL, AllowPrivate: true})); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Do(ctx, "app-1", "loose", Request{Path: "/api/x"}); errCode(err) != httpx.CodeDenied {
		t.Fatalf("loopback without a CIDR: %v", err)
	}

	// AllowPrivate + 127.0.0.0/8 works (GET with no method specified defaults to GET).
	if _, err := reg.Upsert(ctx, grantConn(Connection{Alias: "lan", Origin: target.URL, AllowPrivate: true, AllowedCIDRs: []string{"127.0.0.0/8"}, Methods: []string{"GET"}})); err != nil {
		t.Fatal(err)
	}
	resp, err := b.Do(ctx, "app-1", "lan", Request{Path: "/api/x"})
	if err != nil {
		t.Fatalf("loopback with policy: %v", err)
	}
	if resp.BodyText != "hello" || resp.Truncated {
		t.Fatalf("resp = %+v", resp)
	}

	// The allowlist narrows even when AllowPrivate is set.
	if _, err := reg.Upsert(ctx, grantConn(Connection{Alias: "wrong-cidr", Origin: target.URL, AllowPrivate: true, AllowedCIDRs: []string{"192.0.2.0/24"}})); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Do(ctx, "app-1", "wrong-cidr", Request{Path: "/api/x"}); errCode(err) != httpx.CodeDenied {
		t.Fatalf("loopback outside CIDR: %v", err)
	}

	// Cloud metadata is always refused, whatever the policy says.
	for _, tc := range []struct{ alias, origin string }{
		{"meta-v4", "http://169.254.169.254"},
		{"meta-v6", "http://[fd00:ec2::254]"},
	} {
		if _, err := reg.Upsert(ctx, grantConn(Connection{Alias: tc.alias, Origin: tc.origin, AllowPrivate: true, AllowedCIDRs: []string{"0.0.0.0/0", "::/0"}})); err != nil {
			t.Fatal(err)
		}
		if _, err := b.Do(ctx, "app-1", tc.alias, Request{Path: "/api/x"}); errCode(err) != httpx.CodeDenied {
			t.Fatalf("metadata origin %s: err = %v, want DENIED", tc.origin, err)
		}
	}

	// A closed port is UNAVAILABLE, not INTERNAL.
	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	deadURL := dead.URL
	dead.Close()
	if _, err := reg.Upsert(ctx, grantConn(Connection{Alias: "dead", Origin: deadURL, AllowPrivate: true, AllowedCIDRs: []string{"127.0.0.0/8"}})); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Do(ctx, "app-1", "dead", Request{Path: "/api/x"}); errCode(err) != httpx.CodeUnavailable {
		t.Fatalf("closed port: %v", err)
	}
}

func TestBrokerLimitsAndTimeout(t *testing.T) {
	bigServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Set-Cookie", "admin=leak")
		w.Header().Set("X-Internal", "leak")
		_, _ = w.Write([]byte(strings.Repeat("A", 4096)))
	}))
	defer bigServer.Close()
	slowServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(600 * time.Millisecond)
		_, _ = w.Write([]byte("late"))
	}))
	defer slowServer.Close()
	badJSON := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("{not json"))
	}))
	defer badJSON.Close()
	binServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write([]byte{0xff, 0xfe, 0x00, 0x01})
	}))
	defer binServer.Close()

	ctx := context.Background()
	b, reg := newTestBroker(t, nil)
	up := func(c Connection) {
		t.Helper()
		c.AllowPrivate, c.AllowedCIDRs = true, []string{"127.0.0.0/8"}
		if _, err := reg.Upsert(ctx, grantConn(c)); err != nil {
			t.Fatal(err)
		}
	}
	up(Connection{Alias: "big", Origin: bigServer.URL, MaxBytes: 1000})
	up(Connection{Alias: "slow", Origin: slowServer.URL, TimeoutMs: 100})
	up(Connection{Alias: "badjson", Origin: badJSON.URL})
	up(Connection{Alias: "bin", Origin: binServer.URL})

	resp, err := b.Do(ctx, "app-1", "big", Request{Path: "/api/x"})
	if err != nil {
		t.Fatalf("big: %v", err)
	}
	if !resp.Truncated || len(resp.BodyText) != 1000 {
		t.Fatalf("truncation failed: len=%d truncated=%v", len(resp.BodyText), resp.Truncated)
	}
	if _, ok := resp.Headers["Set-Cookie"]; ok {
		t.Fatal("response cookies forwarded")
	}
	if _, ok := resp.Headers["X-Internal"]; ok {
		t.Fatal("response headers not filtered")
	}
	if resp.Headers["Content-Type"] != "application/octet-stream" {
		t.Fatalf("content-type dropped: %+v", resp.Headers)
	}

	_, err = b.Do(ctx, "app-1", "slow", Request{Path: "/api/x"})
	if code := errCode(err); code != httpx.CodeTimeout {
		t.Fatalf("slow server: err = %v (%s), want TIMEOUT", err, code)
	}

	if _, err := b.Do(ctx, "app-1", "badjson", Request{Path: "/api/x"}); errCode(err) != httpx.CodeUnavailable {
		t.Fatalf("malformed JSON: %v", err)
	}

	resp, err = b.Do(ctx, "app-1", "bin", Request{Path: "/api/x"})
	if err != nil {
		t.Fatalf("bin: %v", err)
	}
	if !strings.HasPrefix(resp.BodyText, "binary response (4 bytes, base64)") {
		t.Fatalf("binary body not described: %q", resp.BodyText)
	}

	// Request body over the connection limit is refused before dialing.
	if _, err := b.Do(ctx, "app-1", "big", Request{Method: "POST", Path: "/api/x", Body: json.RawMessage(strings.Repeat("b", 1001))}); errCode(err) != httpx.CodeQuota {
		t.Fatalf("oversized request: %v", err)
	}
}

func TestQueryAndHeadersForwarded(t *testing.T) {
	var rawQuery, gotCT, gotETagIn string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rawQuery = r.URL.RawQuery
		gotCT = r.Header.Get("Content-Type")
		gotETagIn = r.Header.Get("If-None-Match")
		w.Header().Set("ETag", `"v7"`)
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"n":1}`))
	}))
	defer srv.Close()

	ctx := context.Background()
	b, reg := newTestBroker(t, nil)
	if _, err := reg.Upsert(ctx, grantConn(Connection{Origin: srv.URL, AllowPrivate: true, AllowedCIDRs: []string{"127.0.0.0/8"}})); err != nil {
		t.Fatal(err)
	}
	resp, err := b.Do(ctx, "app-1", "test-api", Request{
		Path:    "/api/search",
		Query:   map[string]string{"q": "a b&c", "+tag": "x"},
		Headers: map[string]string{"Content-Type": "application/json", "If-None-Match": `"v6"`, "Cookie": "session=admin"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rawQuery, "q=a+b%26c") && !strings.Contains(rawQuery, "q=a%20b%26c") {
		t.Fatalf("query not encoded: %q", rawQuery)
	}
	if !strings.Contains(rawQuery, "%2Btag=") {
		t.Fatalf("query key not encoded: %q", rawQuery)
	}
	if gotCT != "application/json" || gotETagIn != `"v6"` {
		t.Fatalf("safe headers dropped: ct=%q etag=%q", gotCT, gotETagIn)
	}
	if resp.Headers["Etag"] != `"v7"` || resp.Headers["Cache-Control"] != "no-store" {
		t.Fatalf("allowed response headers dropped: %+v", resp.Headers)
	}
	if !json.Valid(resp.Body) {
		t.Fatalf("json body = %q", resp.Body)
	}
}

func TestBrokerScrubsReflectedCredential(t *testing.T) {
	secret := "fake+secret/value"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.Header().Set("Etag", r.Header.Get("Authorization"))
		w.Header().Set("Set-Cookie", secret)
		w.WriteHeader(500)
		fmt.Fprint(w, r.Header.Get("Authorization"), " ", url.QueryEscape(secret), " ", base64.StdEncoding.EncodeToString([]byte(secret)), " ", hex.EncodeToString([]byte(secret)))
	}))
	defer upstream.Close()
	b, reg := newTestBroker(t, &fakeResolver{value: []byte(secret)})
	_, err := reg.Upsert(context.Background(), grantConn(Connection{Origin: upstream.URL, AllowPrivate: true, AllowedCIDRs: []string{"127.0.0.0/8"}, SecretName: "test.secret", Inject: Inject{Header: "Authorization", Format: "Bearer {secret}"}}))
	if err != nil {
		t.Fatal(err)
	}
	out, err := b.Do(context.Background(), "app-1", "test-api", Request{Path: "/api/test"})
	if err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(out)
	for _, v := range []string{secret, url.QueryEscape(secret), base64.StdEncoding.EncodeToString([]byte(secret)), hex.EncodeToString([]byte(secret)), "Set-Cookie"} {
		if strings.Contains(string(encoded), v) {
			t.Fatalf("credential leaked: %s", encoded)
		}
	}
	if out.Status != 500 || !strings.Contains(out.BodyText, "[redacted]") {
		t.Fatalf("unexpected response: %+v", out)
	}
}

// RR47-001: the scrub is a byte scan and SafeTransport disables decompression, so the broker must
// never negotiate or accept an encoded upstream body.

// gzipBytes compresses plain at run time (never store compressed fixtures in the repo).
func gzipBytes(t *testing.T, plain []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(plain); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// guestVisible is everything an app could observe from a failed brokered call: the rendered problem
// body, its status line and the in-process error text.
func guestVisible(t *testing.T, err error) string {
	t.Helper()
	if err == nil {
		t.Fatal("expected a broker error, got nil")
	}
	rec := httptest.NewRecorder()
	httpx.WriteError(rec, httptest.NewRequest(http.MethodPost, "/apps/app-1/connections/test-api/call", nil), err)
	return fmt.Sprintf("%d %s %v", rec.Code, rec.Body.String(), err)
}

// echoAuthServer returns a server whose body echoes the injected Authorization header, so the scrub
// (or its absence) is observable, plus whatever header setter the case supplies.
func echoAuthServer(t *testing.T, transform func([]byte) []byte, headers func(http.Header)) (string, func() string) {
	t.Helper()
	var mu sync.Mutex
	var encoded []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		encoded = nil
		mu.Unlock()
		body := []byte("upstream says: " + r.Header.Get("Authorization"))
		if transform != nil {
			body = transform(body)
		}
		w.Header().Set("Content-Type", "text/plain")
		if headers != nil {
			headers(w.Header())
		}
		_, _ = w.Write(body)
		mu.Lock()
		encoded = body
		mu.Unlock()
	}))
	t.Cleanup(srv.Close)
	return srv.URL, func() string {
		mu.Lock()
		defer mu.Unlock()
		return string(encoded)
	}
}

func brokerForOrigin(t *testing.T, origin string, secret string) *Broker {
	t.Helper()
	b, reg := newTestBroker(t, &fakeResolver{value: []byte(secret)})
	if _, err := reg.Upsert(context.Background(), grantConn(Connection{
		Origin:       origin,
		AllowPrivate: true,
		AllowedCIDRs: []string{"127.0.0.0/8"},
		SecretName:   "svc.token",
		Inject:       Inject{Header: "Authorization", Format: "Bearer {secret}"},
	})); err != nil {
		t.Fatal(err)
	}
	return b
}

func TestBrokerRefusesGzippedUpstreamBody(t *testing.T) {
	const secret = "gzip-scrub-canary"
	// Long, repetitive filler so flate actually Huffman-codes the body instead of emitting a stored
	// block (a stored block would leave the plaintext secret visible in the fixture itself).
	upstream := strings.Repeat("alpha bravo charlie delta ", 80) + " | upstream says: Bearer " + secret
	gz := gzipBytes(t, []byte(upstream))
	if strings.Contains(string(gz), secret) {
		t.Fatal("fixture is not compressed")
	}
	origin, _ := echoAuthServer(t, func([]byte) []byte { return gz }, func(h http.Header) {
		h.Set("Content-Encoding", "gzip")
	})
	b := brokerForOrigin(t, origin, secret)

	out, err := b.Do(context.Background(), "app-1", "test-api", Request{Path: "/api/x"})
	if out != nil {
		t.Fatalf("encoded body must not be returned: %+v", out)
	}
	if code := errCode(err); code != httpx.CodeUnavailable {
		t.Fatalf("err = %v (%s), want UNAVAILABLE", err, code)
	}
	p := &httpx.Problem{}
	if !errors.As(err, &p) || p.Message != contentEncodedMessage {
		t.Fatalf("message = %v, want %q", err, contentEncodedMessage)
	}
	vis := guestVisible(t, err)
	gzB64 := base64.StdEncoding.EncodeToString(gz)
	for _, v := range []string{secret, gzB64, string(gz), "gzip-scrub"} {
		if strings.Contains(vis, v) {
			t.Fatalf("refusal echoed upstream bytes or the secret (%q): %s", v, vis)
		}
	}
}

func TestBrokerRefusesUppercaseAndListedContentEncoding(t *testing.T) {
	const secret = "gzip-case-canary"
	for _, ce := range []string{"GZIP", "gzip, identity", "identity, gzip", "br", "deflate", "zstd", "gzip;q=1.0", "unknown-encoding"} {
		origin, _ := echoAuthServer(t, func(b []byte) []byte { return b }, func(h http.Header) {
			h.Set("Content-Encoding", ce)
		})
		b := brokerForOrigin(t, origin, secret)
		_, err := b.Do(context.Background(), "app-1", "test-api", Request{Path: "/api/x"})
		vis := guestVisible(t, err)
		if errCode(err) != httpx.CodeUnavailable {
			t.Fatalf("Content-Encoding %q: err = %v (%s), want UNAVAILABLE", ce, err, errCode(err))
		}
		if strings.Contains(vis, secret) {
			t.Fatalf("Content-Encoding %q: refusal leaked the secret: %s", ce, vis)
		}
	}
}

func TestBrokerAcceptsIdentityContentEncodingAndScrubs(t *testing.T) {
	const secret = "identity-scrub-canary"
	// Absent, empty, and identity (any case/spacing) are all "not encoded": the body must still be
	// returned and still scrubbed.
	for _, ce := range []string{"", "identity", "IDENTITY", " identity "} {
		origin, got := echoAuthServer(t, nil, func(h http.Header) {
			if ce == "" {
				return
			}
			h.Set("Content-Encoding", ce)
		})
		b := brokerForOrigin(t, origin, secret)
		out, err := b.Do(context.Background(), "app-1", "test-api", Request{Path: "/api/x"})
		if err != nil {
			t.Fatalf("Content-Encoding %q: Do: %v", ce, err)
		}
		if !strings.Contains(got(), secret) {
			t.Fatalf("Content-Encoding %q: upstream never echoed the secret: %q", ce, got())
		}
		encoded, _ := json.Marshal(out)
		if strings.Contains(string(encoded), secret) {
			t.Fatalf("Content-Encoding %q: secret not scrubbed: %s", ce, encoded)
		}
		if !strings.Contains(out.BodyText, "[redacted]") {
			t.Fatalf("Content-Encoding %q: body not scrubbed: %+v", ce, out)
		}
		if _, ok := out.Headers["Content-Encoding"]; ok {
			t.Fatalf("Content-Encoding %q: encoding header reached the caller", ce)
		}
	}
}

func TestBrokerForcesIdentityAcceptEncoding(t *testing.T) {
	const secret = "accept-encoding-canary"
	var gotAE []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAE = r.Header.Values("Accept-Encoding")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()
	b := brokerForOrigin(t, srv.URL, secret)

	// A guest trying to negotiate compression (a plain header, or one smuggled with odd casing) must
	// never influence the wire request.
	for _, headers := range []map[string]string{
		nil,
		{"Accept-Encoding": "gzip, br, zstd"},
		{"accept-ENCODING": "gzip"},
	} {
		gotAE = nil
		if _, err := b.Do(context.Background(), "app-1", "test-api", Request{Path: "/api/x", Headers: headers}); err != nil {
			t.Fatalf("headers %v: Do: %v", headers, err)
		}
		if len(gotAE) != 1 || gotAE[0] != "identity" {
			t.Fatalf("headers %v: upstream saw Accept-Encoding %v, want [identity]", headers, gotAE)
		}
	}
}

func TestBrokerAllowsChunkedTransferEncoding(t *testing.T) {
	const secret = "chunked-canary"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		// No Content-Length, so the framing is chunked; this must stay usable.
		_, _ = fmt.Fprint(w, "upstream says: Bearer ", secret)
	}))
	defer srv.Close()
	b := brokerForOrigin(t, srv.URL, secret)
	out, err := b.Do(context.Background(), "app-1", "test-api", Request{Path: "/api/x"})
	if err != nil {
		t.Fatalf("chunked response: %v", err)
	}
	if !strings.Contains(out.BodyText, "[redacted]") || strings.Contains(out.BodyText, secret) {
		t.Fatalf("chunked body not scrubbed: %+v", out)
	}
}

func TestRefusesEncodingUnit(t *testing.T) {
	h := func(vals ...string) http.Header {
		hd := http.Header{}
		for _, v := range vals {
			hd.Add("Content-Encoding", v)
		}
		return hd
	}
	ok := [][]any{
		{h(), []string(nil)},
		{h(""), []string{}},
		{h("identity"), []string{"chunked"}},
		{h("Identity"), []string{"Identity"}},
		{h("identity", "identity"), []string(nil)},
	}
	for _, tc := range ok {
		if refusesEncoding(tc[0].(http.Header), tc[1].([]string)) {
			t.Errorf("Content-Encoding %v / TransferEncoding %v: refused, want accepted", tc[0], tc[1])
		}
	}
	bad := [][]any{
		{h("gzip"), []string(nil)},
		{h("gzip, identity"), []string(nil)},
		{h("identity"), []string{"gzip"}},
		{h("identity"), []string{"chunked", "compress"}},
		{h("br"), []string{"chunked"}},
		{h("identity", "gzip"), []string(nil)},
	}
	for _, tc := range bad {
		if !refusesEncoding(tc[0].(http.Header), tc[1].([]string)) {
			t.Errorf("Content-Encoding %v / TransferEncoding %v: accepted, want refused", tc[0], tc[1])
		}
	}
}
