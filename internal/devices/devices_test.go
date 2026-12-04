package devices

import (
	"context"
	"crypto/ecdsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/testutil"
)

// newTestServer mounts the service routes under /api/v1 with an optional admin
// actor, mimicking the api middleware (method routing, body limits, request id,
// actor context).
func newTestServer(t *testing.T, svc *Service, actor *httpx.Actor) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	for _, rt := range svc.Routes() {
		rt := rt
		pattern := rt.Method + " /api/v1" + rt.Pattern
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			max := rt.MaxBody
			if max == 0 {
				max = 1 << 20
			}
			r.Body = http.MaxBytesReader(w, r.Body, max)
			ctx := httpx.WithRequestID(r.Context(), httpx.NewID())
			if actor != nil {
				ctx = httpx.WithActor(ctx, actor)
			}
			r = r.WithContext(ctx)
			if err := rt.Handler(w, r); err != nil {
				httpx.WriteError(w, r, err)
			}
		})
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func testAdminActor(t *testing.T) *httpx.Actor {
	t.Helper()
	return &httpx.Actor{Kind: httpx.ActorAdmin, ID: "admin-1", Scopes: []string{"admin"}}
}

type errorBody struct {
	Error struct {
		Code    string         `json:"code"`
		Message string         `json:"message"`
		Details map[string]any `json:"details"`
	} `json:"error"`
}

// doJSON issues a JSON request and returns status, decoded body (as raw JSON) and
// the parsed error code when the response is an error.
func doJSON(t *testing.T, method, url string, body any, headers map[string]string) (int, json.RawMessage, string) {
	t.Helper()
	var reader *strings.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = strings.NewReader(string(b))
	} else {
		reader = strings.NewReader("")
	}
	req, err := http.NewRequest(method, url, reader)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var raw json.RawMessage
	if err := json.NewDecoder(resp.Body).Decode(&raw); err != nil {
		t.Fatalf("decode response %d: %v", resp.StatusCode, err)
	}
	code := ""
	var eb errorBody
	if json.Unmarshal(raw, &eb) == nil && eb.Error.Code != "" {
		code = eb.Error.Code
	}
	return resp.StatusCode, raw, code
}

// seedDevice creates a device row plus one access/refresh pair via the service and
// returns the device id and raw tokens.
func seedDevice(t *testing.T, svc *Service, key *ecdsa.PrivateKey) (string, string, string) {
	t.Helper()
	ctx := context.Background()
	db := svc.db
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	jwk := string(jwkJSONRaw(t, key))
	jwkMap := jwkMapOf(key)
	tp, err := ThumbprintEC(jwkMap["x"], jwkMap["y"])
	if err != nil {
		t.Fatal(err)
	}
	var deviceID string
	err = tx.QueryRowContext(ctx, `SELECT id FROM devices WHERE jwk_thumbprint = ?`, tp).Scan(&deviceID)
	if err != nil {
		deviceID, err = svc.CreateFromEnrollment(ctx, tx, "test-device", "watchos", jwk, tp, "0.1.0")
		if err != nil {
			t.Fatal(err)
		}
	}
	access, refresh, err := svc.IssueTokens(ctx, tx, deviceID, tp)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return deviceID, access, refresh
}

func jwkJSONRaw(t *testing.T, key *ecdsa.PrivateKey) []byte {
	t.Helper()
	b, err := json.Marshal(jwkMapOf(key))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestCreateFromEnrollmentAndIssueTokens(t *testing.T) {
	db := testutil.DB(t)
	clk := testutil.NewClock()
	svc := New(db, clk.Now)
	key := testKey(t)
	deviceID, access, refresh := seedDevice(t, svc, key)

	if !strings.HasPrefix(access, AccessPrefix) || !strings.HasPrefix(refresh, RefreshPrefix) {
		t.Fatalf("bad token prefixes: %q %q", access, refresh)
	}
	d, err := svc.Get(context.Background(), deviceID)
	if err != nil {
		t.Fatal(err)
	}
	if d.Status != "active" || d.Platform != "watchos" || d.RuntimeVersion != "0.1.0" {
		t.Fatalf("bad device row: %+v", d)
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM device_tokens WHERE device_id = ?`, deviceID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("tokens = %d, want 2", n)
	}
	// Only hashes are stored: the stored hash must equal sha256 hex of the token.
	var stored string
	if err := db.QueryRow(`SELECT token_hash FROM device_tokens WHERE device_id = ? AND kind = 'access'`, deviceID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(access))
	if stored != hex.EncodeToString(sum[:]) {
		t.Fatalf("stored hash %q != sha256 hex of token", stored)
	}
}

func TestAuthenticateRequest(t *testing.T) {
	db := testutil.DB(t)
	clk := testutil.NewClock()
	svc := New(db, clk.Now)
	key := testKey(t)
	deviceID, access, _ := seedDevice(t, svc, key)

	mkReq := func(accessToken, proof string) *http.Request {
		r := httptest.NewRequest("GET", "http://127.0.0.1:9999/api/v1/devices", nil)
		if accessToken != "" {
			r.Header.Set("Authorization", "DPoP "+accessToken)
		}
		if proof != "" {
			r.Header.Set("DPoP", proof)
		}
		return r
	}
	proofFor := func(k *ecdsa.PrivateKey, accessToken string, jti string) string {
		now := clk.Now()
		c := proofClaims{JTI: jti, HTM: "GET", HTU: "http://127.0.0.1:9999/api/v1/devices", Iat: now.Unix()}
		if accessToken != "" {
			c.Ath = athOf(accessToken)
		}
		return buildProof(t, k, c)
	}

	t.Run("no auth headers", func(t *testing.T) {
		a, err := svc.AuthenticateRequest(mkReq("", ""))
		if err != nil || a != nil {
			t.Fatalf("got (%v, %v), want (nil, nil)", a, err)
		}
	})
	t.Run("valid", func(t *testing.T) {
		a, err := svc.AuthenticateRequest(mkReq(access, proofFor(key, access, "jti-a1")))
		if err != nil {
			t.Fatal(err)
		}
		if a == nil || a.Kind != httpx.ActorDevice || a.ID != deviceID {
			t.Fatalf("got %v", a)
		}
	})
	t.Run("missing DPoP header", func(t *testing.T) {
		_, err := svc.AuthenticateRequest(mkReq(access, ""))
		if err == nil || problemCode(t, err) != httpx.CodeUnauthenticated {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("missing ath", func(t *testing.T) {
		_, err := svc.AuthenticateRequest(mkReq(access, proofFor(key, "", "jti-a2")))
		if err == nil || problemCode(t, err) != httpx.CodeUnauthenticated {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("access token with different key proof", func(t *testing.T) {
		other := testKey(t)
		_, err := svc.AuthenticateRequest(mkReq(access, proofFor(other, access, "jti-a3")))
		if err == nil || problemCode(t, err) != httpx.CodeUnauthenticated {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("unknown access token", func(t *testing.T) {
		_, err := svc.AuthenticateRequest(mkReq(AccessPrefix+base64.RawURLEncoding.EncodeToString(make([]byte, 32)), proofFor(key, "smush_dat_"+base64.RawURLEncoding.EncodeToString(make([]byte, 32)), "jti-a4")))
		if err == nil || problemCode(t, err) != httpx.CodeUnauthenticated {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("expired access token", func(t *testing.T) {
		deviceID2, access2, _ := seedDevice(t, svc, key)
		_ = deviceID2
		clk.Advance(AccessTTL + time.Second)
		_, err := svc.AuthenticateRequest(mkReq(access2, proofFor(key, access2, "jti-a5")))
		if err == nil || problemCode(t, err) != httpx.CodeUnauthenticated {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("revoked device rejected on next request", func(t *testing.T) {
		deviceIDR, accessR, _ := seedDevice(t, svc, key)
		if err := svc.Revoke(context.Background(), deviceIDR); err != nil {
			t.Fatal(err)
		}
		_, err := svc.AuthenticateRequest(mkReq(accessR, proofFor(key, accessR, "jti-a6")))
		if err == nil || problemCode(t, err) != httpx.CodeUnauthenticated {
			t.Fatalf("got %v", err)
		}
		// And so does the original device's token (its device was revoked above in
		// the "valid" subtest's shared device: revoke it explicitly now).
		if err := svc.Revoke(context.Background(), deviceID); err != nil {
			t.Fatal(err)
		}
		_, err = svc.AuthenticateRequest(mkReq(access, proofFor(key, access, "jti-a8")))
		if err == nil || problemCode(t, err) != httpx.CodeUnauthenticated {
			t.Fatalf("got %v", err)
		}
	})
}

func TestLastSeenAtThrottling(t *testing.T) {
	db := testutil.DB(t)
	clk := testutil.NewClock()
	svc := New(db, clk.Now)
	key := testKey(t)
	deviceID, access, _ := seedDevice(t, svc, key)

	proof := func(jti string) string {
		c := proofClaims{JTI: jti, HTM: "GET", HTU: "http://127.0.0.1:9999/api/v1/devices", Iat: clk.Now().Unix(), Ath: athOf(access)}
		return buildProof(t, key, c)
	}
	req := func(p string) *http.Request {
		r := httptest.NewRequest("GET", "http://127.0.0.1:9999/api/v1/devices", nil)
		r.Header.Set("Authorization", "DPoP "+access)
		r.Header.Set("DPoP", p)
		return r
	}
	getLastSeen := func() *time.Time {
		d, err := svc.Get(context.Background(), deviceID)
		if err != nil {
			t.Fatal(err)
		}
		return d.LastSeenAt
	}

	if _, err := svc.AuthenticateRequest(req(proof("jti-ls1"))); err != nil {
		t.Fatal(err)
	}
	first := getLastSeen()
	if first == nil {
		t.Fatal("last_seen_at not set after first request")
	}
	clk.Advance(30 * time.Second)
	if _, err := svc.AuthenticateRequest(req(proof("jti-ls2"))); err != nil {
		t.Fatal(err)
	}
	if got := getLastSeen(); got == nil || !got.Equal(*first) {
		t.Fatalf("last_seen_at changed within one minute: %v -> %v", first, got)
	}
	clk.Advance(90 * time.Second)
	if _, err := svc.AuthenticateRequest(req(proof("jti-ls3"))); err != nil {
		t.Fatal(err)
	}
	if got := getLastSeen(); got == nil || !got.After(*first) {
		t.Fatalf("last_seen_at not updated after one minute: %v", got)
	}
}

func TestRefreshRotation(t *testing.T) {
	db := testutil.DB(t)
	clk := testutil.NewClock()
	svc := New(db, clk.Now)
	key := testKey(t)
	_, _, refresh := seedDevice(t, svc, key)

	srv := newTestServer(t, svc, testAdminActor(t))
	refreshURL := srv.URL + "/api/v1/auth/refresh"
	proof := func(jti string) string {
		c := proofClaims{JTI: jti, HTM: "POST", HTU: refreshURL, Iat: clk.Now().Unix()}
		return buildProof(t, key, c)
	}
	headers := func(p string) map[string]string { return map[string]string{"DPoP": p} }

	t.Run("valid rotation", func(t *testing.T) {
		status, raw, code := doJSON(t, "POST", refreshURL, map[string]string{"refreshToken": refresh}, headers(proof("jti-r1")))
		if status != 200 || code != "" {
			t.Fatalf("status=%d code=%s body=%s", status, code, raw)
		}
		var res struct {
			AccessToken  string `json:"accessToken"`
			RefreshToken string `json:"refreshToken"`
			TokenType    string `json:"tokenType"`
			ExpiresIn    int    `json:"expiresIn"`
		}
		if err := json.Unmarshal(raw, &res); err != nil {
			t.Fatal(err)
		}
		if res.TokenType != "DPoP" || res.ExpiresIn != 900 || res.AccessToken == "" || res.RefreshToken == "" || res.RefreshToken == refresh {
			t.Fatalf("bad rotation result: %+v", res)
		}
		// The new access token works with the same key.
		c := proofClaims{JTI: "jti-r2", HTM: "GET", HTU: srv.URL + "/api/v1/devices", Iat: clk.Now().Unix(), Ath: athOf(res.AccessToken)}
		r := httptest.NewRequest("GET", srv.URL+"/api/v1/devices", nil)
		r.Header.Set("Authorization", "DPoP "+res.AccessToken)
		r.Header.Set("DPoP", buildProof(t, key, c))
		a, err := svc.AuthenticateRequest(r)
		if err != nil || a == nil {
			t.Fatalf("new access token rejected: %v", err)
		}
		_ = res
		// Old refresh is now used: reuse revokes the family.
		status, _, code = doJSON(t, "POST", refreshURL, map[string]string{"refreshToken": refresh}, headers(proof("jti-r3")))
		if status != 401 || code != httpx.CodeUnauthenticated {
			t.Fatalf("reuse: status=%d code=%s, want 401 UNAUTHENTICATED", status, code)
		}
		// Whole family revoked: the rotated refresh no longer works either.
		status, _, code = doJSON(t, "POST", refreshURL, map[string]string{"refreshToken": res.RefreshToken}, headers(proof("jti-r4")))
		if status != 401 || code != httpx.CodeUnauthenticated {
			t.Fatalf("family revoked: status=%d code=%s, want 401 UNAUTHENTICATED", status, code)
		}
		// The rotated access token is also revoked.
		r2 := httptest.NewRequest("GET", srv.URL+"/api/v1/devices", nil)
		r2.Header.Set("Authorization", "DPoP "+res.AccessToken)
		r2.Header.Set("DPoP", buildProof(t, key, proofClaims{JTI: "jti-r5", HTM: "GET", HTU: srv.URL + "/api/v1/devices", Iat: clk.Now().Unix(), Ath: athOf(res.AccessToken)}))
		if _, err := svc.AuthenticateRequest(r2); err == nil || problemCode(t, err) != httpx.CodeUnauthenticated {
			t.Fatalf("rotated access token should be revoked, got %v", err)
		}
	})

	t.Run("refresh with ath is rejected", func(t *testing.T) {
		_, _, refresh2 := seedDevice(t, svc, key)
		c := proofClaims{JTI: "jti-r6", HTM: "POST", HTU: refreshURL, Iat: clk.Now().Unix(), Ath: athOf("anything")}
		_, _, code := doJSON(t, "POST", refreshURL, map[string]string{"refreshToken": refresh2}, headers(buildProof(t, key, c)))
		if code != httpx.CodeInvalidArgument {
			t.Fatalf("code=%s, want INVALID_ARGUMENT", code)
		}
	})

	t.Run("refresh proof signed by different key", func(t *testing.T) {
		other := testKey(t)
		_, _, refresh3 := seedDevice(t, svc, key)
		c := proofClaims{JTI: "jti-r7", HTM: "POST", HTU: refreshURL, Iat: clk.Now().Unix()}
		_, _, code := doJSON(t, "POST", refreshURL, map[string]string{"refreshToken": refresh3}, headers(buildProof(t, other, c)))
		if code != httpx.CodeUnauthenticated {
			t.Fatalf("code=%s, want UNAUTHENTICATED", code)
		}
	})

	t.Run("unknown refresh token", func(t *testing.T) {
		_, _, code := doJSON(t, "POST", refreshURL, map[string]string{"refreshToken": RefreshPrefix + base64.RawURLEncoding.EncodeToString(make([]byte, 32))}, headers(proof("jti-r8")))
		if code != httpx.CodeUnauthenticated {
			t.Fatalf("code=%s, want UNAUTHENTICATED", code)
		}
	})

	t.Run("expired refresh token", func(t *testing.T) {
		_, _, refresh4 := seedDevice(t, svc, key)
		clk.Advance(RefreshTTL + time.Minute)
		_, _, code := doJSON(t, "POST", refreshURL, map[string]string{"refreshToken": refresh4}, headers(proof("jti-r9")))
		if code != httpx.CodeUnauthenticated {
			t.Fatalf("code=%s, want UNAUTHENTICATED", code)
		}
	})
}

// TestRefreshBogusTokensWriteNoReplayRows (M3-001): N valid self-signed proofs
// with fresh jtis but bogus (well-formed, unknown) refresh tokens are rejected
// with 401 and write ZERO rows to the replay store.
func TestRefreshBogusTokensWriteNoReplayRows(t *testing.T) {
	db := testutil.DB(t)
	clk := testutil.NewClock()
	svc := New(db, clk.Now)
	key := testKey(t)
	seedDevice(t, svc, key) // a device exists; the tokens below are bogus

	srv := newTestServer(t, svc, testAdminActor(t))
	refreshURL := srv.URL + "/api/v1/auth/refresh"

	var seed [32]byte
	const n = 10
	for i := 0; i < n; i++ {
		seed[0] = byte(i) // distinct well-formed-but-unknown token each round
		bogus := RefreshPrefix + base64.RawURLEncoding.EncodeToString(seed[:])
		c := proofClaims{JTI: fmt.Sprintf("bogus-%d", i), HTM: "POST", HTU: refreshURL, Iat: clk.Now().Unix()}
		status, _, code := doJSON(t, "POST", refreshURL, map[string]string{"refreshToken": bogus},
			map[string]string{"DPoP": buildProof(t, key, c)})
		if status != 401 || code != httpx.CodeUnauthenticated {
			t.Fatalf("attempt %d: status=%d code=%s, want 401 UNAUTHENTICATED", i, status, code)
		}
	}
	var rows int
	if err := db.QueryRow(`SELECT count(*) FROM dpop_jti`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 0 {
		t.Fatalf("%d bogus refreshes wrote %d replay rows, want 0", n, rows)
	}
}

// TestRefreshWrongKeyWritesNothing (M3-001): a valid refresh token presented
// with a proof signed by a different key is rejected before the jti is
// admitted, so nothing is written to the replay store.
func TestRefreshWrongKeyWritesNothing(t *testing.T) {
	db := testutil.DB(t)
	clk := testutil.NewClock()
	svc := New(db, clk.Now)
	key := testKey(t)
	other := testKey(t)
	_, _, refresh := seedDevice(t, svc, key) // token bound to key

	srv := newTestServer(t, svc, testAdminActor(t))
	refreshURL := srv.URL + "/api/v1/auth/refresh"
	c := proofClaims{JTI: "wrongkey-1", HTM: "POST", HTU: refreshURL, Iat: clk.Now().Unix()}
	status, _, code := doJSON(t, "POST", refreshURL, map[string]string{"refreshToken": refresh},
		map[string]string{"DPoP": buildProof(t, other, c)})
	if status != 401 || code != httpx.CodeUnauthenticated {
		t.Fatalf("status=%d code=%s, want 401 UNAUTHENTICATED", status, code)
	}
	var rows int
	if err := db.QueryRow(`SELECT count(*) FROM dpop_jti`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 0 {
		t.Fatalf("wrong-key refresh wrote %d replay rows, want 0", rows)
	}
}

// TestRefreshReplayStillProtected (M3-001): a valid refresh still admits its
// proof jti to the replay store, so replaying the same proof (against the
// freshly rotated token) is DENIED.
func TestRefreshReplayStillProtected(t *testing.T) {
	db := testutil.DB(t)
	clk := testutil.NewClock()
	svc := New(db, clk.Now)
	key := testKey(t)
	_, _, refresh := seedDevice(t, svc, key)

	srv := newTestServer(t, svc, testAdminActor(t))
	refreshURL := srv.URL + "/api/v1/auth/refresh"
	proof := buildProof(t, key, proofClaims{JTI: "replay-route", HTM: "POST", HTU: refreshURL, Iat: clk.Now().Unix()})

	status, raw, code := doJSON(t, "POST", refreshURL, map[string]string{"refreshToken": refresh},
		map[string]string{"DPoP": proof})
	if status != 200 || code != "" {
		t.Fatalf("valid refresh: status=%d code=%s body=%s", status, code, raw)
	}
	var res struct {
		RefreshToken string `json:"refreshToken"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		t.Fatal(err)
	}
	// The same proof is replayed against the freshly rotated token: the jti is
	// already in the replay store, so the second use is DENIED.
	status, _, code = doJSON(t, "POST", refreshURL, map[string]string{"refreshToken": res.RefreshToken},
		map[string]string{"DPoP": proof})
	if status != 403 || code != httpx.CodeDenied {
		t.Fatalf("replay: status=%d code=%s, want 403 DENIED", status, code)
	}
}

func TestDeviceRoutes(t *testing.T) {
	db := testutil.DB(t)
	clk := testutil.NewClock()
	svc := New(db, clk.Now)
	key := testKey(t)
	deviceID, _, _ := seedDevice(t, svc, key)
	srv := newTestServer(t, svc, testAdminActor(t))

	t.Run("list", func(t *testing.T) {
		status, raw, code := doJSON(t, "GET", srv.URL+"/api/v1/devices", nil, nil)
		if status != 200 || code != "" {
			t.Fatalf("status=%d code=%s", status, code)
		}
		var page struct {
			Items []Device `json:"items"`
		}
		if err := json.Unmarshal(raw, &page); err != nil {
			t.Fatal(err)
		}
		if len(page.Items) != 1 || page.Items[0].ID != deviceID {
			t.Fatalf("bad list: %+v", page)
		}
	})
	t.Run("get", func(t *testing.T) {
		status, raw, code := doJSON(t, "GET", srv.URL+"/api/v1/devices/"+deviceID, nil, nil)
		if status != 200 || code != "" {
			t.Fatalf("status=%d code=%s body=%s", status, code, raw)
		}
		var d Device
		if err := json.Unmarshal(raw, &d); err != nil {
			t.Fatal(err)
		}
		if d.ID != deviceID {
			t.Fatalf("bad device: %+v", d)
		}
	})
	t.Run("get unknown", func(t *testing.T) {
		_, _, code := doJSON(t, "GET", srv.URL+"/api/v1/devices/00000000-0000-7000-8000-000000000000", nil, nil)
		if code != httpx.CodeNotFound {
			t.Fatalf("code=%s, want NOT_FOUND", code)
		}
	})
	t.Run("revoke without confirm", func(t *testing.T) {
		_, _, code := doJSON(t, "POST", srv.URL+"/api/v1/devices/"+deviceID+"/revoke", map[string]any{"confirm": false}, nil)
		if code != httpx.CodeInvalidArgument {
			t.Fatalf("code=%s, want INVALID_ARGUMENT", code)
		}
	})
	t.Run("revoke", func(t *testing.T) {
		status, _, code := doJSON(t, "POST", srv.URL+"/api/v1/devices/"+deviceID+"/revoke", map[string]any{"confirm": true}, nil)
		if status != 200 || code != "" {
			t.Fatalf("status=%d code=%s", status, code)
		}
		d, err := svc.Get(context.Background(), deviceID)
		if err != nil {
			t.Fatal(err)
		}
		if d.Status != "revoked" || d.RevokedAt == nil {
			t.Fatalf("device not revoked: %+v", d)
		}
		var n int
		if err := db.QueryRow(`SELECT count(*) FROM device_tokens WHERE device_id = ? AND revoked_at IS NOT NULL`, deviceID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 2 {
			t.Fatalf("revoked tokens = %d, want 2", n)
		}
		// Idempotent second revoke.
		status, _, code = doJSON(t, "POST", srv.URL+"/api/v1/devices/"+deviceID+"/revoke", map[string]any{"confirm": true}, nil)
		if status != 200 || code != "" {
			t.Fatalf("second revoke: status=%d code=%s", status, code)
		}
	})
	t.Run("revoke unknown", func(t *testing.T) {
		_, _, code := doJSON(t, "POST", srv.URL+"/api/v1/devices/00000000-0000-7000-8000-000000000000/revoke", map[string]any{"confirm": true}, nil)
		if code != httpx.CodeNotFound {
			t.Fatalf("code=%s, want NOT_FOUND", code)
		}
	})
	t.Run("requires admin", func(t *testing.T) {
		srvAnon := newTestServer(t, svc, nil)
		_, _, code := doJSON(t, "GET", srvAnon.URL+"/api/v1/devices", nil, nil)
		if code != httpx.CodeUnauthenticated {
			t.Fatalf("code=%s, want UNAUTHENTICATED", code)
		}
	})
	t.Run("requires devices scope", func(t *testing.T) {
		srvNoScope := newTestServer(t, svc, &httpx.Actor{Kind: httpx.ActorAdmin, ID: "admin-2", Scopes: []string{"logs.read"}})
		_, _, code := doJSON(t, "GET", srvNoScope.URL+"/api/v1/devices", nil, nil)
		if code != httpx.CodeForbidden {
			t.Fatalf("code=%s, want FORBIDDEN", code)
		}
	})
}

func TestPurgeJTI(t *testing.T) {
	db := testutil.DB(t)
	clk := testutil.NewClock()
	ctx := context.Background()
	// Expired row (TTL 5 min passed) and fresh row.
	if _, err := db.Exec(`INSERT INTO dpop_jti (jti, seen_at, expires_at) VALUES ('old', '2026-01-02T02:59:00Z', '2026-01-02T03:04:00Z')`); err != nil {
		t.Fatal(err)
	}
	freshExp := clk.Now().Add(5 * time.Minute)
	if _, err := db.Exec(`INSERT INTO dpop_jti (jti, seen_at, expires_at) VALUES ('fresh', ?, ?)`,
		freshExp.Format("2006-01-02T15:04:05Z"), freshExp.Format("2006-01-02T15:04:05Z")); err != nil {
		t.Fatal(err)
	}
	if err := PurgeJTI(ctx, db, clk.Now()); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM dpop_jti`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("rows after purge = %d, want 1", n)
	}
	var jti string
	if err := db.QueryRow(`SELECT jti FROM dpop_jti`).Scan(&jti); err != nil {
		t.Fatal(err)
	}
	if jti != "fresh" {
		t.Fatalf("surviving jti = %q, want fresh", jti)
	}
}
