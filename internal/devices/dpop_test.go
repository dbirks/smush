package devices

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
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

// testKey returns a fresh random P-256 key.
func testKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// pad32 left-pads big.Int coordinate bytes to 32.
func pad32(b []byte) []byte {
	if len(b) == 32 {
		return b
	}
	out := make([]byte, 32)
	copy(out[32-len(b):], b)
	return out
}

func jwkMapOf(k *ecdsa.PrivateKey) map[string]string {
	pub := &ecdsa.PublicKey{Curve: elliptic.P256(), X: k.X, Y: k.Y}
	return map[string]string{
		"kty": "EC",
		"crv": "P-256",
		"x":   base64.RawURLEncoding.EncodeToString(pad32(pub.X.Bytes())),
		"y":   base64.RawURLEncoding.EncodeToString(pad32(pub.Y.Bytes())),
	}
}

// proofClaims is the DPoP JWT claim set used by tests and fixtures.
type proofClaims struct {
	JTI string `json:"jti"`
	HTM string `json:"htm"`
	HTU string `json:"htu"`
	Iat any    `json:"iat"`
	Ath string `json:"ath,omitempty"`
	// Nonce is the server-issued nonce (RFC 9449 §8); empty omits the claim.
	Nonce string `json:"nonce,omitempty"`
}

// buildProof signs the claims with key under header {typ: dpop+jwt, alg: ES256, jwk}.
func buildProof(t *testing.T, key *ecdsa.PrivateKey, claims proofClaims) string {
	t.Helper()
	signer, err := jose.NewSigner(
		jose.SigningKey{Algorithm: jose.ES256, Key: key},
		(&jose.SignerOptions{}).WithType("dpop+jwt").WithHeader("jwk", jwkMapOf(key)),
	)
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(claims)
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

func athOf(accessToken string) string {
	sum := sha256.Sum256([]byte(accessToken))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func problemCode(t *testing.T, err error) string {
	t.Helper()
	var p *httpx.Problem
	if !httpxAsProblem(err, &p) {
		t.Fatalf("error %v is not a *httpx.Problem", err)
	}
	return p.Code
}

func httpxAsProblem(err error, target **httpx.Problem) bool {
	for err != nil {
		if p, ok := err.(*httpx.Problem); ok {
			*target = p
			return true
		}
		type unwrapper interface{ Unwrap() error }
		u, ok := err.(unwrapper)
		if !ok {
			return false
		}
		err = u.Unwrap()
	}
	return false
}

const fixtureHTU = "https://smush.example/api/v1/enrollments/poll"

func TestVerifyProofValid(t *testing.T) {
	key := testKey(t)
	db := testutil.DB(t)
	ctx := context.Background()
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	proof := buildProof(t, key, proofClaims{
		JTI: "jti-1", HTM: "POST", HTU: fixtureHTU, Iat: now.Unix(),
	})
	got, err := VerifyProof(ctx, db, now, proof, "POST", fixtureHTU, "")
	if err != nil {
		t.Fatal(err)
	}
	want, err := ThumbprintEC(jwkMapOf(key)["x"], jwkMapOf(key)["y"])
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("thumbprint = %q, want %q", got, want)
	}

	// htu query/fragment normalisation: a proof issued for the bare URL must still
	// match when the request URL carries a query.
	if _, err := VerifyProof(ctx, db, now, buildProof(t, key, proofClaims{
		JTI: "jti-2", HTM: "POST", HTU: fixtureHTU, Iat: now.Unix(),
	}), "POST", fixtureHTU+"?x=1#frag", ""); err != nil {
		t.Fatalf("query/fragment should be ignored: %v", err)
	}
}

func TestVerifyProofWithATH(t *testing.T) {
	key := testKey(t)
	db := testutil.DB(t)
	ctx := context.Background()
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	token := "smush_dat_abc"
	if _, err := VerifyProof(ctx, db, now, buildProof(t, key, proofClaims{
		JTI: "jti-ath", HTM: "GET", HTU: fixtureHTU, Iat: now.Unix(), Ath: athOf(token),
	}), "GET", fixtureHTU, token); err != nil {
		t.Fatal(err)
	}
	// missing ath while an access token is presented
	if _, err := VerifyProof(ctx, db, now, buildProof(t, key, proofClaims{
		JTI: "jti-ath-missing", HTM: "GET", HTU: fixtureHTU, Iat: now.Unix(),
	}), "GET", fixtureHTU, token); err == nil || problemCode(t, err) != httpx.CodeInvalidArgument {
		t.Fatalf("want INVALID_ARGUMENT for missing ath, got %v", err)
	}
	// wrong ath
	if _, err := VerifyProof(ctx, db, now, buildProof(t, key, proofClaims{
		JTI: "jti-ath-wrong", HTM: "GET", HTU: fixtureHTU, Iat: now.Unix(), Ath: athOf("other"),
	}), "GET", fixtureHTU, token); err == nil || problemCode(t, err) != httpx.CodeInvalidArgument {
		t.Fatalf("want INVALID_ARGUMENT for wrong ath, got %v", err)
	}
	// ath on a token request (no access token) is rejected
	if _, err := VerifyProof(ctx, db, now, buildProof(t, key, proofClaims{
		JTI: "jti-ath-extra", HTM: "POST", HTU: fixtureHTU, Iat: now.Unix(), Ath: athOf(token),
	}), "POST", fixtureHTU, ""); err == nil || problemCode(t, err) != httpx.CodeInvalidArgument {
		t.Fatalf("want INVALID_ARGUMENT for stray ath, got %v", err)
	}
}

func TestVerifyProofReplay(t *testing.T) {
	key := testKey(t)
	db := testutil.DB(t)
	ctx := context.Background()
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	proof := buildProof(t, key, proofClaims{
		JTI: "jti-replay", HTM: "POST", HTU: fixtureHTU, Iat: now.Unix(),
	})
	if _, err := VerifyProof(ctx, db, now, proof, "POST", fixtureHTU, ""); err != nil {
		t.Fatalf("first use: %v", err)
	}
	_, err := VerifyProof(ctx, db, now, proof, "POST", fixtureHTU, "")
	if err == nil || problemCode(t, err) != httpx.CodeDenied {
		t.Fatalf("want DENIED replay, got %v", err)
	}
	if !strings.Contains(err.Error(), "replayed") {
		t.Fatalf("want replayed message, got %q", err.Error())
	}
}

func TestVerifyProofNegatives(t *testing.T) {
	key := testKey(t)
	db := testutil.DB(t)
	ctx := context.Background()
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	valid := func(mutate func(*proofClaims)) string {
		c := proofClaims{JTI: "jti-neg", HTM: "POST", HTU: fixtureHTU, Iat: now.Unix()}
		mutate(&c)
		return buildProof(t, key, c)
	}

	t.Run("htm mismatch", func(t *testing.T) {
		p := valid(func(c *proofClaims) { c.HTM = "GET" })
		_, err := VerifyProof(ctx, db, now, p, "POST", fixtureHTU, "")
		if err == nil || problemCode(t, err) != httpx.CodeInvalidArgument {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("htu mismatch", func(t *testing.T) {
		p := valid(func(c *proofClaims) { c.HTU = "https://other.example/api/v1/enrollments/poll" })
		_, err := VerifyProof(ctx, db, now, p, "POST", fixtureHTU, "")
		if err == nil || problemCode(t, err) != httpx.CodeInvalidArgument {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("iat skew beyond window", func(t *testing.T) {
		p := valid(func(c *proofClaims) { c.Iat = now.Add(61 * time.Second).Unix() })
		_, err := VerifyProof(ctx, db, now, p, "POST", fixtureHTU, "")
		if err == nil || problemCode(t, err) != httpx.CodeInvalidArgument {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("iat within window", func(t *testing.T) {
		p := valid(func(c *proofClaims) { c.Iat = now.Add(-59 * time.Second).Unix() })
		if _, err := VerifyProof(ctx, db, now, p, "POST", fixtureHTU, ""); err != nil {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("iat as float", func(t *testing.T) {
		p := valid(func(c *proofClaims) { c.Iat = float64(now.Unix()); c.JTI = "jti-float" })
		if _, err := VerifyProof(ctx, db, now, p, "POST", fixtureHTU, ""); err != nil {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("missing jti", func(t *testing.T) {
		p := valid(func(c *proofClaims) { c.JTI = "" })
		_, err := VerifyProof(ctx, db, now, p, "POST", fixtureHTU, "")
		if err == nil || problemCode(t, err) != httpx.CodeInvalidArgument {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("jti too long", func(t *testing.T) {
		p := valid(func(c *proofClaims) { c.JTI = strings.Repeat("a", 65) })
		_, err := VerifyProof(ctx, db, now, p, "POST", fixtureHTU, "")
		if err == nil || problemCode(t, err) != httpx.CodeInvalidArgument {
			t.Fatalf("got %v", err)
		}
	})
	t.Run("missing proof", func(t *testing.T) {
		_, err := VerifyProof(ctx, db, now, "", "POST", fixtureHTU, "")
		if err == nil || problemCode(t, err) != httpx.CodeInvalidArgument {
			t.Fatalf("got %v", err)
		}
	})
}

func TestVerifyProofBadAlgorithm(t *testing.T) {
	db := testutil.DB(t)
	ctx := context.Background()
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	key := testKey(t)
	claims, _ := json.Marshal(proofClaims{JTI: "jti-alg", HTM: "POST", HTU: fixtureHTU, Iat: now.Unix()})

	t.Run("HS256", func(t *testing.T) {
		signer, err := jose.NewSigner(
			jose.SigningKey{Algorithm: jose.HS256, Key: make([]byte, 32)},
			(&jose.SignerOptions{}).WithType("dpop+jwt").WithHeader("jwk", jwkMapOf(key)),
		)
		if err != nil {
			t.Fatal(err)
		}
		sig, err := signer.Sign(claims)
		if err != nil {
			t.Fatal(err)
		}
		compact, err := sig.CompactSerialize()
		if err != nil {
			t.Fatal(err)
		}
		_, err = VerifyProof(ctx, db, now, compact, "POST", fixtureHTU, "")
		if err == nil || problemCode(t, err) != httpx.CodeInvalidArgument {
			t.Fatalf("got %v", err)
		}
	})

	t.Run("none", func(t *testing.T) {
		// alg none compact JWS: header.payload. (empty signature)
		hdr := base64.RawURLEncoding.EncodeToString(mustJSON(t, map[string]any{
			"typ": "dpop+jwt", "alg": "none", "jwk": jwkMapOf(key),
		}))
		pl := base64.RawURLEncoding.EncodeToString(claims)
		_, err := VerifyProof(ctx, db, now, hdr+"."+pl+".", "POST", fixtureHTU, "")
		if err == nil || problemCode(t, err) != httpx.CodeInvalidArgument {
			t.Fatalf("got %v", err)
		}
	})
}

func TestVerifyProofBadHeaders(t *testing.T) {
	key := testKey(t)
	db := testutil.DB(t)
	ctx := context.Background()
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	claims := proofClaims{JTI: "jti-hdr", HTM: "POST", HTU: fixtureHTU, Iat: now.Unix()}

	t.Run("typ not dpop+jwt", func(t *testing.T) {
		signer, err := jose.NewSigner(
			jose.SigningKey{Algorithm: jose.ES256, Key: key},
			(&jose.SignerOptions{}).WithType("JWT").WithHeader("jwk", jwkMapOf(key)),
		)
		if err != nil {
			t.Fatal(err)
		}
		payload, _ := json.Marshal(claims)
		sig, err := signer.Sign(payload)
		if err != nil {
			t.Fatal(err)
		}
		compact, _ := sig.CompactSerialize()
		_, err = VerifyProof(ctx, db, now, compact, "POST", fixtureHTU, "")
		if err == nil || problemCode(t, err) != httpx.CodeInvalidArgument {
			t.Fatalf("got %v", err)
		}
	})

	t.Run("jwk carries private d", func(t *testing.T) {
		jwk := jwkMapOf(key)
		jwk["d"] = base64.RawURLEncoding.EncodeToString(pad32(key.D.Bytes()))
		signer, err := jose.NewSigner(
			jose.SigningKey{Algorithm: jose.ES256, Key: key},
			(&jose.SignerOptions{}).WithType("dpop+jwt").WithHeader("jwk", jwk),
		)
		if err != nil {
			t.Fatal(err)
		}
		payload, _ := json.Marshal(claims)
		sig, err := signer.Sign(payload)
		if err != nil {
			t.Fatal(err)
		}
		compact, _ := sig.CompactSerialize()
		_, err = VerifyProof(ctx, db, now, compact, "POST", fixtureHTU, "")
		if err == nil || problemCode(t, err) != httpx.CodeInvalidArgument {
			t.Fatalf("got %v", err)
		}
	})

	t.Run("jwk crv P-384", func(t *testing.T) {
		big, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		pub := &ecdsa.PublicKey{Curve: elliptic.P384(), X: big.X, Y: big.Y}
		jwk := map[string]string{
			"kty": "EC", "crv": "P-384",
			"x": base64.RawURLEncoding.EncodeToString(pub.X.FillBytes(make([]byte, 48))),
			"y": base64.RawURLEncoding.EncodeToString(pub.Y.FillBytes(make([]byte, 48))),
		}
		signer, err := jose.NewSigner(
			jose.SigningKey{Algorithm: jose.ES256, Key: key},
			(&jose.SignerOptions{}).WithType("dpop+jwt").WithHeader("jwk", jwk),
		)
		if err != nil {
			t.Fatal(err)
		}
		payload, _ := json.Marshal(claims)
		sig, err := signer.Sign(payload)
		if err != nil {
			t.Fatal(err)
		}
		compact, _ := sig.CompactSerialize()
		_, err = VerifyProof(ctx, db, now, compact, "POST", fixtureHTU, "")
		if err == nil || problemCode(t, err) != httpx.CodeInvalidArgument {
			t.Fatalf("got %v", err)
		}
	})
}

func TestVerifyProofBadSignature(t *testing.T) {
	key := testKey(t)
	db := testutil.DB(t)
	ctx := context.Background()
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	proof := buildProof(t, key, proofClaims{JTI: "jti-sig", HTM: "POST", HTU: fixtureHTU, Iat: now.Unix()})
	// Tamper with the payload: swap in a different (valid b64) claim set.
	hdr, rest, ok := strings.Cut(proof, ".")
	if !ok {
		t.Fatal("bad proof shape")
	}
	_, sigPart, _ := strings.Cut(rest, ".")
	forge := base64.RawURLEncoding.EncodeToString(mustJSON(t, map[string]any{
		"jti": "jti-sig", "htm": "POST", "htu": fixtureHTU, "iat": now.Unix() + 30,
	}))
	_, err := VerifyProof(ctx, db, now, hdr+"."+forge+"."+sigPart, "POST", fixtureHTU, "")
	if err == nil || problemCode(t, err) != httpx.CodeInvalidArgument {
		t.Fatalf("want INVALID_ARGUMENT for tampered payload, got %v", err)
	}
}

func TestRequestURL(t *testing.T) {
	t.Run("plain", func(t *testing.T) {
		r := httptest.NewRequest("POST", "http://127.0.0.1:9000/api/v1/enrollments/poll?x=1", nil)
		if got := RequestURL(r, false); got != "http://127.0.0.1:9000/api/v1/enrollments/poll" {
			t.Fatalf("got %q", got)
		}
	})
	t.Run("tls", func(t *testing.T) {
		req := http.Request{Host: "smush.example", URL: mustURL(t, "https://smush.example/api/v1/x")}
		req.TLS = &tls.ConnectionState{}
		if got := RequestURL(&req, false); got != "https://smush.example/api/v1/x" {
			t.Fatalf("got %q", got)
		}
	})
	t.Run("x-forwarded-proto only with trustProxy", func(t *testing.T) {
		r := httptest.NewRequest("GET", "http://smush.example/api/v1/x", nil)
		r.Header.Set("X-Forwarded-Proto", "https")
		if got := RequestURL(r, false); got != "http://smush.example/api/v1/x" {
			t.Fatalf("untrusted proxy leaked: got %q", got)
		}
		if got := RequestURL(r, true); got != "https://smush.example/api/v1/x" {
			t.Fatalf("trusted proxy ignored: got %q", got)
		}
	})
	t.Run("x-forwarded-proto garbage ignored", func(t *testing.T) {
		r := httptest.NewRequest("GET", "http://smush.example/", nil)
		r.Header.Set("X-Forwarded-Proto", "gopher,https")
		if got := RequestURL(r, true); got != "http://smush.example/" {
			t.Fatalf("got %q", got)
		}
	})
	// RR8-001: an escaped reserved character in the path must stay escaped, so
	// NormalizeHTU sees the byte sequence the client signed rather than the
	// server-decoded path (r.URL.Path would turn %2F into a literal '/').
	t.Run("escaped reserved path character kept escaped", func(t *testing.T) {
		r := httptest.NewRequest("POST", "http://smush.example:8443/api/v1/apps/x%2Fy/install?nonce=1#frag", nil)
		if got, want := RequestURL(r, false), "http://smush.example:8443/api/v1/apps/x%2Fy/install"; got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
		if r.URL.Path != "/api/v1/apps/x/y/install" {
			t.Fatalf("fixture: decoded path = %q", r.URL.Path)
		}
	})
	t.Run("unreserved escape reaches normalisation", func(t *testing.T) {
		r := httptest.NewRequest("GET", "http://smush.example/api/v1/%7Euser/x", nil)
		if got, want := RequestURL(r, false), "http://smush.example/api/v1/%7Euser/x"; got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
		// NormalizeHTU decodes unreserved escapes on both sides, so the escaped
		// and the plain form of the same request URL agree.
		n, err := NormalizeHTU(RequestURL(r, false))
		if err != nil {
			t.Fatal(err)
		}
		if n != "http://smush.example/api/v1/~user/x" {
			t.Fatalf("normalised = %q", n)
		}
	})
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func mustURL(t *testing.T, s string) *url.URL {
	t.Helper()
	u, err := url.Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// TestNormalizeHTU (M3-004): the shared htu normalisation rule — lowercased
// scheme+host, default port dropped, unreserved-char percent-decoding only,
// query/fragment stripped, significant path and trailing slash kept.
func TestNormalizeHTU(t *testing.T) {
	cases := []struct {
		name    string
		in      string
		want    string
		wantErr bool
	}{
		{"identity", "https://example.com/api/v1/x", "https://example.com/api/v1/x", false},
		{"uppercase host + default https port", "https://EXAMPLE.COM:443/api/v1/x", "https://example.com/api/v1/x", false},
		{"default http port dropped", "http://EXAMPLE.com:80/x", "http://example.com/x", false},
		{"non-default https port kept", "https://example.com:8443/x", "https://example.com:8443/x", false},
		{"non-default http port kept", "http://example.com:8080/x", "http://example.com:8080/x", false},
		{"query stripped", "https://example.com/x?a=1", "https://example.com/x", false},
		{"fragment stripped", "https://example.com/x#f", "https://example.com/x", false},
		{"query and fragment stripped", "https://example.com/x?a=1#f", "https://example.com/x", false},
		{"unreserved %7E decoded", "https://example.com/%7Euser/x", "https://example.com/~user/x", false},
		{"unreserved %5F decoded", "https://example.com/%5Fx", "https://example.com/_x", false},
		{"reserved escape kept (slash)", "https://example.com/a%2Fb", "https://example.com/a%2Fb", false},
		{"reserved escape kept (space)", "https://example.com/a%20b", "https://example.com/a%20b", false},
		{"path case preserved", "https://example.com/aB/x", "https://example.com/aB/x", false},
		{"ipv6 default port dropped", "https://[::1]:443/x", "https://[::1]/x", false},
		{"relative rejected", "/api/v1/x", "", true},
		{"schemeless rejected", "example.com/x", "", true},
		{"non-http scheme rejected", "ftp://example.com/x", "", true},
		{"missing host rejected", "https:///x", "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := NormalizeHTU(tc.in)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("want error, got %q", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("got error: %v", err)
			}
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}

	t.Run("equivalences", func(t *testing.T) {
		eq := func(a, b string) {
			na, errA := NormalizeHTU(a)
			nb, errB := NormalizeHTU(b)
			if errA != nil || errB != nil {
				t.Fatalf("normalise %q / %q: %v / %v", a, b, errA, errB)
			}
			if na != nb {
				t.Fatalf("%q and %q must match: %q vs %q", a, b, na, nb)
			}
		}
		neq := func(a, b string) {
			na, _ := NormalizeHTU(a)
			nb, _ := NormalizeHTU(b)
			if na == nb {
				t.Fatalf("%q and %q must differ, both %q", a, b, na)
			}
		}
		eq("https://EXAMPLE.COM:443/api", "https://example.com/api")
		eq("https://example.com/%7Euser", "https://example.com/~user")
		neq("https://example.com/api/", "https://example.com/api")     // trailing slash significant
		neq("https://example.com:8443/api", "https://example.com/api") // different port rejected
		neq("https://example.com/a%2Fb", "https://example.com/a/b")
	})
}

// TestAdmitJTICapFailsClosed (M3-001): replay admission is bounded by a cap on
// live rows and fails closed (UNAVAILABLE, retryable) at the cap without
// writing; under the cap, a duplicate jti is still DENIED.
func TestAdmitJTICapFailsClosed(t *testing.T) {
	db := testutil.DB(t)
	clk := testutil.NewClock()
	ctx := context.Background()
	now := clk.Now()

	const cap = 3
	for i := 1; i <= cap; i++ {
		if err := admitJTI(ctx, db, now, fmt.Sprintf("a%d", i), cap); err != nil {
			t.Fatalf("admit %d: %v", i, err)
		}
	}
	err := admitJTI(ctx, db, now, "overflow", cap)
	if err == nil || problemCode(t, err) != httpx.CodeUnavailable {
		t.Fatalf("want UNAVAILABLE at the cap, got %v", err)
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM dpop_jti`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != cap {
		t.Fatalf("rows = %d, want %d (fail-closed must not write)", n, cap)
	}

	// Under the cap, a duplicate jti is a replay (DENIED).
	db2 := testutil.DB(t)
	if err := admitJTI(ctx, db2, now, "r1", 10); err != nil {
		t.Fatal(err)
	}
	err = admitJTI(ctx, db2, now, "r1", 10)
	if err == nil || problemCode(t, err) != httpx.CodeDenied {
		t.Fatalf("want DENIED replay, got %v", err)
	}
}
