package devices

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/testutil"

	"github.com/go-jose/go-jose/v4"
)

// Coverage tests for the token rotation rules (A-02) and the strict DPoP proof
// profile (AC-03, ADR-0006). The point of these tests is the rejection side: what a
// device may not do with a token, what a proof may not claim, and what state a
// rejection must leave behind.

const (
	cov3Body     = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA" // base64url of 32 zero bytes
	cov3Method   = "POST"
	cov3URL      = "https://smush.example/api/v1/auth/refresh"
	cov3RefToken = RefreshPrefix + cov3Body
)

// cov3Sign signs payload with key under a dpop+jwt header; the jwk header can be
// omitted to exercise the "proof must carry its key" rule.
func cov3Sign(t *testing.T, key *ecdsa.PrivateKey, payload []byte, withJWK bool) string {
	t.Helper()
	opts := (&jose.SignerOptions{}).WithType("dpop+jwt")
	if withJWK {
		opts = opts.WithHeader("jwk", jwkMapOf(key))
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: key}, opts)
	if err != nil {
		t.Fatal(err)
	}
	sig, err := signer.Sign(payload)
	if err != nil {
		t.Fatal(err)
	}
	compact, err := sig.CompactSerialize()
	if err != nil {
		t.Fatal(err)
	}
	return compact
}

func cov3Claims(jti, htu string, iat any) []byte {
	b, err := json.Marshal(proofClaims{JTI: jti, HTM: cov3Method, HTU: htu, Iat: iat})
	if err != nil {
		panic(err)
	}
	return b
}

// TestCoverageCheckRefreshTokenRejects pins the read-only authentication step of
// /auth/refresh (M3-001): every rejection is an UNAUTHENTICATED problem and, apart
// from the reuse case, writes nothing.
func TestCoverageCheckRefreshTokenRejects(t *testing.T) {
	ctx := context.Background()
	db := cov2DB(t)
	clk := testutil.NewClock()
	svc := New(db, clk.Now)
	key := testKey(t)
	tp := thumbprintOf(t, key)
	deviceID, _, refresh := seedDevice(t, svc, key)
	hash, err := validateTokenFormat(refresh, RefreshPrefix)
	if err != nil {
		t.Fatal(err)
	}
	setToken := func(col string, val any) {
		t.Helper()
		q := fmt.Sprintf(`UPDATE device_tokens SET %s=? WHERE device_id=? AND kind='refresh'`, col)
		if _, err := db.Exec(q, val, deviceID); err != nil {
			t.Fatalf("set %s: %v", col, err)
		}
	}

	t.Run("unknown token", func(t *testing.T) {
		ghost, _ := validateTokenFormat(cov3RefToken, RefreshPrefix)
		err := svc.checkRefreshToken(ctx, ghost, tp)
		if err == nil || problemCode(t, err) != httpx.CodeUnauthenticated || !strings.Contains(err.Error(), "invalid refresh token") {
			t.Fatalf("got %v, want an invalid-refresh-token denial", err)
		}
	})
	t.Run("signed by a different key", func(t *testing.T) {
		err := svc.checkRefreshToken(ctx, hash, "tp-of-another-device")
		if err == nil || problemCode(t, err) != httpx.CodeUnauthenticated || !strings.Contains(err.Error(), "key mismatch") {
			t.Fatalf("got %v, want a key-binding denial", err)
		}
	})
	t.Run("expiry unreadable", func(t *testing.T) {
		setToken("expires_at", "yesterday")
		defer setToken("expires_at", clk.Now().Add(RefreshTTL).UTC().Format("2006-01-02T15:04:05Z"))
		err := svc.checkRefreshToken(ctx, hash, tp)
		if err == nil || !strings.Contains(err.Error(), "bad time") {
			t.Fatalf("got %v, want the storage-time parse failure", err)
		}
	})
	t.Run("expired", func(t *testing.T) {
		setToken("expires_at", "2020-01-01T00:00:00Z")
		defer setToken("expires_at", clk.Now().Add(RefreshTTL).UTC().Format("2006-01-02T15:04:05Z"))
		err := svc.checkRefreshToken(ctx, hash, tp)
		if err == nil || problemCode(t, err) != httpx.CodeUnauthenticated || !strings.Contains(err.Error(), "expired") {
			t.Fatalf("got %v, want an expired denial", err)
		}
	})
	t.Run("revoked token", func(t *testing.T) {
		setToken("revoked_at", clk.Now().UTC().Format("2006-01-02T15:04:05Z"))
		defer setToken("revoked_at", nil)
		err := svc.checkRefreshToken(ctx, hash, tp)
		if err == nil || !strings.Contains(err.Error(), "revoked") {
			t.Fatalf("got %v, want a revoked denial", err)
		}
	})
	t.Run("device revoked", func(t *testing.T) {
		if _, err := db.Exec(`UPDATE devices SET status='revoked'`); err != nil {
			t.Fatal(err)
		}
		defer func() {
			if _, err := db.Exec(`UPDATE devices SET status='active', revoked_at=NULL`); err != nil {
				t.Fatal(err)
			}
		}()
		err := svc.checkRefreshToken(ctx, hash, tp)
		if err == nil || !strings.Contains(err.Error(), "device is not active") {
			t.Fatalf("got %v, want a device-status denial", err)
		}
	})
	t.Run("reuse revokes the whole family", func(t *testing.T) {
		setToken("used_at", clk.Now().UTC().Format("2006-01-02T15:04:05Z"))
		err := svc.checkRefreshToken(ctx, hash, tp)
		if err == nil || problemCode(t, err) != httpx.CodeUnauthenticated || !strings.Contains(err.Error(), "reuse detected") {
			t.Fatalf("got %v, want the reuse denial (A-02)", err)
		}
		var live int
		if err := db.QueryRow(`SELECT count(*) FROM device_tokens WHERE revoked_at IS NULL`).Scan(&live); err != nil {
			t.Fatal(err)
		}
		if live != 0 {
			t.Fatalf("live tokens = %d, want the rotation family revoked", live)
		}
	})
	t.Run("family revocation blocked", func(t *testing.T) {
		setToken("revoked_at", nil)
		cov2Trigger(t, db, "cov3_no_family_upd", `BEFORE UPDATE ON device_tokens BEGIN SELECT RAISE(ABORT, 'cov3 family revoke blocked'); END`)
		err := svc.checkRefreshToken(ctx, hash, tp)
		cov2ErrHas(t, err, "devices: revoke token family")
	})
	t.Run("lookup failure", func(t *testing.T) {
		if _, err := db.Exec(`DROP TABLE device_tokens`); err != nil {
			t.Fatal(err)
		}
		cov2ErrHas(t, svc.checkRefreshToken(ctx, hash, tp), "devices: look up refresh token")
	})
}

// TestCoverageRotateRefreshRejects (A-02): only an unused, unrevoked, in-date refresh
// token bound to the proof key rotates, and a rejected rotation never mints tokens.
func TestCoverageRotateRefreshRejects(t *testing.T) {
	ctx := context.Background()
	db := cov2DB(t)
	clk := testutil.NewClock()
	svc := New(db, clk.Now)
	key := testKey(t)
	tp := thumbprintOf(t, key)
	deviceID, _, refresh := seedDevice(t, svc, key)

	live := func() (int, int) {
		var tokens, used int
		if err := db.QueryRow(`SELECT count(*) FROM device_tokens WHERE device_id=?`, deviceID).Scan(&tokens); err != nil {
			t.Fatal(err)
		}
		if err := db.QueryRow(`SELECT count(*) FROM device_tokens WHERE device_id=? AND used_at IS NOT NULL`, deviceID).Scan(&used); err != nil {
			t.Fatal(err)
		}
		return tokens, used
	}
	reject := func(name, token, thumb string, want string) {
		t.Helper()
		a, r, err := svc.RotateRefresh(ctx, thumb, token)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%s: got (%q, %q, %v), want %q", name, a, r, err, want)
		}
		if a != "" || r != "" {
			t.Fatalf("%s: rejected rotation returned tokens", name)
		}
	}

	reject("malformed token", "not-a-token", tp, "malformed token")
	reject("wrong token class", AccessPrefix+cov3Body, tp, "malformed token")
	reject("missing key binding", cov3RefToken, "", "missing key binding")
	reject("unknown token", cov3RefToken, tp, "invalid refresh token")
	reject("signed by another key", refresh, "tp-of-another-device", "key mismatch")

	t.Run("expiry unreadable", func(t *testing.T) {
		if _, err := db.Exec(`UPDATE device_tokens SET expires_at='yesterday' WHERE device_id=?`, deviceID); err != nil {
			t.Fatal(err)
		}
		defer func() {
			if _, err := db.Exec(`UPDATE device_tokens SET expires_at=? WHERE device_id=?`, clk.Now().Add(RefreshTTL).UTC().Format("2006-01-02T15:04:05Z"), deviceID); err != nil {
				t.Fatal(err)
			}
		}()
		_, _, err := svc.RotateRefresh(ctx, tp, refresh)
		cov2ErrHas(t, err, "bad time")
	})

	t.Run("expired", func(t *testing.T) {
		clk.Advance(RefreshTTL + time.Second)
		defer clk.Advance(-(RefreshTTL + time.Second))
		_, _, err := svc.RotateRefresh(ctx, tp, refresh)
		if err == nil || problemCode(t, err) != httpx.CodeUnauthenticated {
			t.Fatalf("got %v, want an UNAUTHENTICATED denial", err)
		}
	})

	t.Run("revoked token", func(t *testing.T) {
		clk2 := testutil.NewClock()
		if _, err := db.Exec(`UPDATE device_tokens SET revoked_at=? WHERE device_id=? AND kind='refresh'`, clk2.Now().UTC().Format("2006-01-02T15:04:05Z"), deviceID); err != nil {
			t.Fatal(err)
		}
		defer func() {
			if _, err := db.Exec(`UPDATE device_tokens SET revoked_at=NULL WHERE device_id=?`, deviceID); err != nil {
				t.Fatal(err)
			}
		}()
		_, _, err := svc.RotateRefresh(ctx, tp, refresh)
		if err == nil || !strings.Contains(err.Error(), "revoked") {
			t.Fatalf("got %v, want a revoked denial", err)
		}
	})

	t.Run("device revoked", func(t *testing.T) {
		if _, err := db.Exec(`UPDATE devices SET status='revoked' WHERE id=?`, deviceID); err != nil {
			t.Fatal(err)
		}
		defer func() {
			if _, err := db.Exec(`UPDATE devices SET status='active', revoked_at=NULL WHERE id=?`, deviceID); err != nil {
				t.Fatal(err)
			}
		}()
		_, _, err := svc.RotateRefresh(ctx, tp, refresh)
		if err == nil || !strings.Contains(err.Error(), "device is not active") {
			t.Fatalf("got %v, want a device-status denial", err)
		}
	})

	t.Run("lookup failure", func(t *testing.T) {
		db2 := cov2DB(t)
		svc2 := New(db2, clk.Now)
		if _, err := db2.Exec(`DROP TABLE device_tokens`); err != nil {
			t.Fatal(err)
		}
		_, _, err := svc2.RotateRefresh(ctx, tp, refresh)
		cov2ErrHas(t, err, "devices: look up refresh token")
	})

	t.Run("used token revokes the family and issues nothing", func(t *testing.T) {
		before, usedBefore := live()
		if before == 0 || usedBefore != 0 {
			t.Fatalf("seed state: tokens=%d used=%d, want an unused pair to start from", before, usedBefore)
		}
		if _, err := db.Exec(`UPDATE device_tokens SET used_at=? WHERE device_id=? AND kind='refresh'`, cov2Time, deviceID); err != nil {
			t.Fatal(err)
		}
		a, r, err := svc.RotateRefresh(ctx, tp, refresh)
		if err == nil || problemCode(t, err) != httpx.CodeUnauthenticated || !strings.Contains(err.Error(), "reuse detected") {
			t.Fatalf("got (%q, %q, %v), want the reuse denial", a, r, err)
		}
		var liveAfter int
		if err := db.QueryRow(`SELECT count(*) FROM device_tokens WHERE device_id=? AND revoked_at IS NULL`, deviceID).Scan(&liveAfter); err != nil {
			t.Fatal(err)
		}
		if liveAfter != 0 {
			t.Fatalf("live tokens = %d, want the whole rotation family revoked (A-02 reuse detection)", liveAfter)
		}
	})

	t.Run("family revocation blocked", func(t *testing.T) {
		if _, err := db.Exec(`UPDATE device_tokens SET revoked_at=NULL WHERE device_id=?`, deviceID); err != nil {
			t.Fatal(err)
		}
		cov2Trigger(t, db, "cov3_no_tok_upd2", `BEFORE UPDATE ON device_tokens BEGIN SELECT RAISE(ABORT, 'cov3 token update blocked'); END`)
		_, _, err := svc.RotateRefresh(ctx, tp, refresh)
		cov2ErrHas(t, err, "devices: revoke token family")
		if _, err := db.Exec(`DROP TRIGGER cov3_no_tok_upd2`); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("issuance failure rolls the rotation back", func(t *testing.T) {
		// A fresh device and pair, so the family revoked above cannot interfere.
		key2 := testKey(t)
		dev2, _, refresh2 := seedDevice(t, svc, key2)
		cov2Trigger(t, db, "cov3_no_tok_ins", `BEFORE INSERT ON device_tokens BEGIN SELECT RAISE(ABORT, 'cov3 token insert blocked'); END`)
		// Blocking the INSERT must roll the whole rotation back: the old refresh
		// token stays unused, so the device can retry instead of losing its family.
		_, _, err := svc.RotateRefresh(ctx, thumbprintOf(t, key2), refresh2)
		cov2ErrHas(t, err, "devices: insert token")
		var used int
		if err := db.QueryRow(`SELECT count(*) FROM device_tokens WHERE device_id=? AND used_at IS NOT NULL`, dev2).Scan(&used); err != nil {
			t.Fatal(err)
		}
		if used != 0 {
			t.Fatalf("used tokens = %d, want the blocked rotation rolled back", used)
		}
	})
}

// TestCoverageRefreshRouteFailures: the unauthenticated route reports the same
// rejections and turns a storage failure into a server error without rotating.
func TestCoverageRefreshRouteFailures(t *testing.T) {
	db := cov2DB(t)
	clk := testutil.NewClock()
	svc := New(db, clk.Now)
	key := testKey(t)
	_, _, refresh := seedDevice(t, svc, key)
	srv := newTestServer(t, svc, testAdminActor(t))
	refreshURL := srv.URL + "/api/v1/auth/refresh"
	proof := func(jti string) string {
		return buildProof(t, key, proofClaims{JTI: jti, HTM: cov3Method, HTU: refreshURL, Iat: clk.Now().Unix()})
	}

	t.Run("malformed body", func(t *testing.T) {
		status, _, code := doJSON(t, http.MethodPost, refreshURL, "not json", map[string]string{"DPoP": proof(cov2NextJTI())})
		if status != http.StatusBadRequest || code != httpx.CodeInvalidArgument {
			t.Fatalf("malformed body -> %d/%s, want 400 INVALID_ARGUMENT", status, code)
		}
	})
	t.Run("unknown token class", func(t *testing.T) {
		status, _, code := doJSON(t, http.MethodPost, refreshURL, map[string]string{"refreshToken": AccessPrefix + cov3Body}, map[string]string{"DPoP": proof(cov2NextJTI())})
		if status != http.StatusUnauthorized || code != httpx.CodeUnauthenticated {
			t.Fatalf("access token as refresh -> %d/%s, want 401", status, code)
		}
	})
	t.Run("rotation blocked", func(t *testing.T) {
		cov2Trigger(t, db, "cov3_no_upd_route", `BEFORE UPDATE ON device_tokens BEGIN SELECT RAISE(ABORT, 'cov3 rotation blocked'); END`)
		status, _, _ := doJSON(t, http.MethodPost, refreshURL, map[string]string{"refreshToken": refresh}, map[string]string{"DPoP": proof(cov2NextJTI())})
		if status < 500 {
			t.Fatalf("blocked rotation -> %d, want a server error", status)
		}
		var used int
		if err := db.QueryRow(`SELECT count(*) FROM device_tokens WHERE used_at IS NOT NULL`).Scan(&used); err != nil {
			t.Fatal(err)
		}
		if used != 0 {
			t.Fatalf("used tokens = %d, want a failed rotation to leave the token fresh", used)
		}
	})
}

// TestCoverageThumbprintECStrictness: RFC 7638 thumbprints are computed over the
// canonical {crv,kty,x,y} form only, so malformed key material is refused instead of
// producing a thumbprint that silently binds two different keys (A-01).
func TestCoverageThumbprintECStrictness(t *testing.T) {
	key := testKey(t)
	jwk := jwkMapOf(key)
	good, err := ThumbprintEC(jwk["x"], jwk["y"])
	if err != nil {
		t.Fatal(err)
	}
	if len(good) == 0 || strings.Contains(good, "=") {
		t.Fatalf("thumbprint %q is not unpadded base64url", good)
	}
	for _, tc := range []struct{ name, x, y, want string }{
		{"missing x", "", jwk["y"], "JWK x is missing"},
		{"missing y", jwk["x"], "A", "JWK y is missing"},
		{"x not base64url", "%%%" + jwk["x"], jwk["y"], "JWK x is not base64url"},
		{"y not base64url", jwk["x"], "%%%" + jwk["y"], "JWK y is not base64url"},
	} {
		_, err := ThumbprintEC(tc.x, tc.y)
		if err == nil || !strings.Contains(err.Error(), tc.want) || problemCode(t, err) != httpx.CodeInvalidArgument {
			t.Fatalf("%s: got %v, want INVALID_ARGUMENT %q", tc.name, err, tc.want)
		}
	}
}

// TestCoverageParsePublicP256 covers the JWK allowlist the DPoP profile depends on:
// public P-256 keys only, exact coordinate widths, points on the curve.
func TestCoverageParsePublicP256(t *testing.T) {
	key := testKey(t)
	jwk := jwkMapOf(key)
	for _, tc := range []struct{ name, raw, want string }{
		{"truncated JSON", `{"kty":"EC"`, "invalid JWK"},
		{"array, not an object", `[1,2]`, "invalid JWK"},
		{"private material", fmt.Sprintf(`{"kty":"EC","crv":"P-256","x":%q,"y":%q,"d":%q}`, jwk["x"], jwk["y"], cov3Body), "invalid JWK"},
		{"not EC", fmt.Sprintf(`{"kty":"RSA","crv":"P-256","x":%q,"y":%q}`, jwk["x"], jwk["y"]), "kty must be EC"},
		{"not P-256", fmt.Sprintf(`{"kty":"EC","crv":"P-384","x":%q,"y":%q}`, jwk["x"], jwk["y"]), "crv must be P-256"},
		{"short x", fmt.Sprintf(`{"kty":"EC","crv":"P-256","x":"%s","y":"%s"}`, cov3Body[:42], jwk["y"]), "x must be 32 bytes"},
		{"short y", fmt.Sprintf(`{"kty":"EC","crv":"P-256","x":"%s","y":"%s"}`, jwk["x"], cov3Body[:42]), "y must be 32 bytes"},
		{"point off the curve", fmt.Sprintf(`{"kty":"EC","crv":"P-256","x":"%s","y":"%s"}`, cov3Body, cov3Body), "not on the P-256 curve"},
	} {
		_, _, err := parsePublicP256(json.RawMessage(tc.raw))
		if err == nil || !strings.Contains(err.Error(), tc.want) || problemCode(t, err) != httpx.CodeInvalidArgument {
			t.Fatalf("%s: got %v, want INVALID_ARGUMENT %q", tc.name, err, tc.want)
		}
	}
	pub, tp, err := parsePublicP256(jwkJSONRaw(t, key))
	if err != nil {
		t.Fatal(err)
	}
	if pub == nil || pub.Curve != elliptic.P256() {
		t.Fatalf("parsed key is not a P-256 key: %v", pub)
	}
	if tp != thumbprintOf(t, key) {
		t.Fatalf("thumbprint %q != %q", tp, thumbprintOf(t, key))
	}
}

// TestCoverageDPoPProofHeaderStrictness exercises verifyProofCore directly, since the
// refresh route runs it before any jti is recorded (M3-001).
func TestCoverageDPoPProofHeaderStrictness(t *testing.T) {
	key := testKey(t)
	clk := testutil.NewClock()
	now := clk.Now()
	good := func(jti string) string {
		return cov3Sign(t, key, cov3Claims(jti, cov3URL, now.Unix()), true)
	}
	check := func(name, proof string, want string) {
		t.Helper()
		_, _, err := verifyProofCore(now, IatSkew, nil, false, proof, cov3Method, cov3URL, "")
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%s: got %v, want %q", name, err, want)
		}
	}

	check("blank proof", "   ", "missing DPoP proof")
	check("garbage", "not-a-jws", "invalid DPoP proof")
	check("no jwk header", cov3Sign(t, key, cov3Claims("cov3-no-jwk", cov3URL, now.Unix()), false), "missing jwk header")
	check("payload is not JSON", cov3Sign(t, key, []byte("this is not a claim set"), true), "invalid DPoP proof claims")
	// A quoted iat is not a NumericDate; encoding/json refuses it with the claim-set
	// error, which is rejection either way (RFC 9449 §4.1).
	check("iat is a JSON string", cov3Sign(t, key, cov3Claims("cov3-iat-str", cov3URL, json.RawMessage(`"tomorrow"`)), true), "invalid DPoP proof claims")
	check("iat not an integer", cov3Sign(t, key, cov3Claims("cov3-iat-frac", cov3URL, json.Number("1767323045.5")), true), "numeric date")
	check("htu wrong scheme", cov3Sign(t, key, cov3Claims("cov3-htu", "ftp://smush.example/api", now.Unix()), true), "absolute http(s) URL")
	check("htu not absolute", cov3Sign(t, key, cov3Claims("cov3-htu2", "/api/v1/auth/refresh", now.Unix()), true), "absolute http(s) URL")

	// The iat form 1767323045.0 is the same instant and must be accepted: only
	// non-integral (or absent) stamps are rejections.
	tp, jti, err := verifyProofCore(now, IatSkew, nil, false,
		cov3Sign(t, key, cov3Claims("cov3-iat-whole-float", cov3URL, json.Number(fmt.Sprintf("%d.0", now.Unix()))), true),
		cov3Method, cov3URL, "")
	if err != nil {
		t.Fatalf("integral float iat rejected: %v", err)
	}
	if jti != "cov3-iat-whole-float" || tp != thumbprintOf(t, key) {
		t.Fatalf("got thumbprint %q jti %q", tp, jti)
	}

	// A request URL that cannot be normalised is a server-side contradiction, not a
	// client denial: the caller gets a plain error, never a 401.
	_, _, err = verifyProofCore(now, IatSkew, nil, false, good("cov3-url"), cov3Method, "not a url", "")
	cov2ErrHas(t, err, "devices: normalise request URL")

	// ath binding (A-02: the proof is bound to one access token).
	token := AccessPrefix + cov3Body
	_, _, err = verifyProofCore(now, IatSkew, nil, false, good("cov3-ath-missing"), cov3Method, cov3URL, token)
	cov2ErrHas(t, err, "missing ath")
	claims := proofClaims{JTI: "cov3-ath-wrong", HTM: cov3Method, HTU: cov3URL, Iat: now.Unix(), Ath: athOf(token + "x")}
	_, _, err = verifyProofCore(now, IatSkew, nil, false, cov3Sign(t, key, mustJSON(t, claims), true), cov3Method, cov3URL, token)
	cov2ErrHas(t, err, "ath does not match")
	_, _, err = verifyProofCore(now, IatSkew, nil, false, cov3Sign(t, key, mustJSON(t, proofClaims{JTI: "cov3-ath-extra", HTM: cov3Method, HTU: cov3URL, Iat: now.Unix(), Ath: athOf(token)}), true), cov3Method, cov3URL, "")
	cov2ErrHas(t, err, "must not carry ath")
}

// TestCoverageRequestURLReconstruction pins how the htu is rebuilt from a request:
// the scheme only comes from TLS or, when explicitly trusted, X-Forwarded-Proto, and
// an empty path still normalises to the origin root.
func TestCoverageRequestURLReconstruction(t *testing.T) {
	plain := func(host, path, fwd string, tlsOn bool) *http.Request {
		r := &http.Request{Method: cov3Method, Host: host, URL: &url.URL{Path: path}, Header: http.Header{}}
		if fwd != "" {
			r.Header.Set("X-Forwarded-Proto", fwd)
		}
		if tlsOn {
			r.TLS = &tls.ConnectionState{Version: tls.VersionTLS13}
		}
		return r
	}
	if got := RequestURL(&http.Request{Method: "GET", URL: &url.URL{}}, false); got != "http://localhost/" {
		t.Fatalf("hostless request = %q, want http://localhost/", got)
	}
	if got := RequestURL(&http.Request{Method: "GET", Host: "smush.example", URL: &url.URL{}}, false); got != "http://smush.example/" {
		t.Fatalf("empty path = %q, want the root path appended", got)
	}
	if got := RequestURL(plain("smush.example", "/api/v1/devices", "https", false), false); got != "http://smush.example/api/v1/devices" {
		t.Fatalf("untrusted proxy header = %q, want the header ignored", got)
	}
	if got := RequestURL(plain("smush.example", "/api/v1/devices", "https, http", false), true); got != "https://smush.example/api/v1/devices" {
		t.Fatalf("trusted proxy header = %q, want the first hop's https", got)
	}
	if got := RequestURL(plain("smush.example", "/x", "javascript", false), true); got != "http://smush.example/x" {
		t.Fatalf("bogus forwarded scheme = %q, want plain http", got)
	}
}

// TestCoverageNonceChallengeErrorShape: the challenge is a 401 problem that unwraps,
// carries the retry nonce, and never leaks it without a challenge to answer.
func TestCoverageNonceChallengeErrorShape(t *testing.T) {
	nm := NewNonceManager(fixtureNonceSecret())
	now := testutil.NewClock().Now()
	ce := nonceChallenge(nm, now, "DPoP proof missing server nonce")
	if ce.Error() != ce.Err.Error() {
		t.Fatalf("Error() = %q, want the wrapped problem text", ce.Error())
	}
	if ce.Unwrap() != error(ce.Err) {
		t.Fatal("Unwrap does not expose the problem")
	}
	nonce, ok := NonceChallenge(ce)
	if !ok || nonce != nm.Current(now) || nonce == "" {
		t.Fatalf("NonceChallenge = (%q, %v), want the current nonce", nonce, ok)
	}
	if got := httpx.Status(ce.Err.Code); got != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", got)
	}
	if _, ok := NonceChallenge(fmt.Errorf("wrapped: %w", ce.Err)); !ok {
		t.Fatal("the challenge is not recoverable from the bare problem")
	}
	if _, ok := NonceChallenge(fmt.Errorf("nothing to see")); ok {
		t.Fatal("NonceChallenge invented a nonce for an unrelated error")
	}
	if SetNonceHeader(nil, ce) {
		t.Fatal("SetNonceHeader accepted a nil writer")
	}
	rec := httptest.NewRecorder()
	if !SetNonceHeader(rec, ce) {
		t.Fatal("SetNonceHeader did not report the header it wrote")
	}
	if got := rec.Header().Get(NonceHeader); got != nm.Current(now) {
		t.Fatalf("%s = %q", NonceHeader, got)
	}
	if got := rec.Header().Get("WWW-Authenticate"); !strings.Contains(got, NonceError) {
		t.Fatalf("WWW-Authenticate = %q, want the use_dpop_nonce sub-error", got)
	}
	if SetNonceHeader(rec, fmt.Errorf("plain problem")) {
		t.Fatal("SetNonceHeader wrote a header for a non-challenge error")
	}
}
