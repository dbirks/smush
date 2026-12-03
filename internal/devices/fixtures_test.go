package devices

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/testutil"

	"github.com/go-jose/go-jose/v4"
)

// dpopFixturesDir is the shared golden-fixture directory (protocol/fixtures/dpop).
const dpopFixturesDir = "../../protocol/fixtures/dpop"

// fixtureIat is the fixed iat used by every fixture (2026-01-02T03:04:05Z, matching
// testutil.NewClock).
var fixtureIat = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC).Unix()

// fixtureKey is the TEST-ONLY P-256 key (private scalar 1, public point = curve
// generator). It is not a secret and never appears in production code paths.
func fixtureKey() *ecdsa.PrivateKey {
	c := elliptic.P256()
	priv := &ecdsa.PrivateKey{Curve: c, D: big.NewInt(1)}
	priv.X = c.Params().Gx
	priv.Y = c.Params().Gy
	return priv
}

// dpopFixture is one golden DPoP proof record.
type dpopFixture struct {
	Proof              string `json:"proof"`
	Method             string `json:"method"`
	HTU                string `json:"htu"`
	Iat                int64  `json:"iat"`
	AccessToken        string `json:"accessToken,omitempty"`
	ExpectedThumbprint string `json:"expectedThumbprint,omitempty"`
	ExpectCode         string `json:"expectCode,omitempty"`
	Note               string `json:"note,omitempty"`
	// RequireNonce mirrors the server nonce policy the fixture is verified under:
	// with true a proof without a nonce claim must be challenged.
	RequireNonce bool `json:"requireNonce,omitempty"`
	// ServerNonce is the nonce the proof carries, for auditability (nonce fixtures only).
	ServerNonce string `json:"serverNonce,omitempty"`
}

const (
	fixtureMethod = "POST"
	fixtureURL    = "https://smush.example/api/v1/enrollments/poll"
	fixtureToken  = "smush_dat_00000000000000000000000000000000"
)

// namedFixture pairs a file name with its content.
type namedFixture struct {
	name string
	f    dpopFixture
}

// buildFixtureProof signs the claims under header {typ, alg, jwk} with the given
// key, allowing per-fixture jwk override.
func buildFixtureProof(key *ecdsa.PrivateKey, claims proofClaims, jwkOverride map[string]string, alg jose.SignatureAlgorithm, typ string) (string, error) {
	jwk := jwkMapOf(key)
	if jwkOverride != nil {
		jwk = jwkOverride
	}
	signer, err := jose.NewSigner(
		jose.SigningKey{Algorithm: alg, Key: key},
		(&jose.SignerOptions{}).WithType(jose.ContentType(typ)).WithHeader("jwk", jwk),
	)
	if err != nil {
		return "", err
	}
	payload, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	sig, err := signer.Sign(payload)
	if err != nil {
		return "", err
	}
	return sig.CompactSerialize()
}

// genDPoPFixtures writes the golden fixtures with the fixed TEST-ONLY key. ECDSA
// signatures are randomized, so the proof strings change on regeneration; the
// fixtures only need to verify, which TestDPoPFixtures checks.
func genDPoPFixtures(t *testing.T) {
	t.Helper()
	key := fixtureKey()
	tp, err := ThumbprintEC(jwkMapOf(key)["x"], jwkMapOf(key)["y"])
	if err != nil {
		t.Fatal(err)
	}
	base := proofClaims{JTI: "fixture-valid", HTM: fixtureMethod, HTU: fixtureURL, Iat: fixtureIat}
	mk := func(jti string) proofClaims { c := base; c.JTI = jti; return c }

	out := []namedFixture{}
	add := func(name string, f dpopFixture) { out = append(out, namedFixture{name, f}) }

	if p, err := buildFixtureProof(key, base, nil, jose.ES256, "dpop+jwt"); err == nil {
		add("proof-valid.json", dpopFixture{Proof: p, Method: fixtureMethod, HTU: fixtureURL, Iat: fixtureIat, ExpectedThumbprint: tp, Note: "valid ES256 proof without ath (poll / token request)"})
	} else {
		t.Fatal(err)
	}

	withATH := mk("fixture-valid-ath")
	withATH.Ath = athOf(fixtureToken)
	if p, err := buildFixtureProof(key, withATH, nil, jose.ES256, "dpop+jwt"); err == nil {
		add("proof-valid-ath.json", dpopFixture{Proof: p, Method: fixtureMethod, HTU: fixtureURL, Iat: fixtureIat, AccessToken: fixtureToken, ExpectedThumbprint: tp, Note: "valid ES256 proof with ath bound to accessToken"})
	} else {
		t.Fatal(err)
	}

	// alg HS256: real HMAC signature, EC jwk header; must be rejected at parse.
	hmacKey := make([]byte, 32)
	for i := range hmacKey {
		hmacKey[i] = byte(i)
	}
	signer, err := jose.NewSigner(
		jose.SigningKey{Algorithm: jose.HS256, Key: hmacKey},
		(&jose.SignerOptions{}).WithType("dpop+jwt").WithHeader("jwk", jwkMapOf(key)),
	)
	if err != nil {
		t.Fatal(err)
	}
	payload, _ := json.Marshal(mk("fixture-bad-alg"))
	if sig, err := signer.Sign(payload); err == nil {
		compact, _ := sig.CompactSerialize()
		add("proof-bad-alg.json", dpopFixture{Proof: compact, Method: fixtureMethod, HTU: fixtureURL, Iat: fixtureIat, ExpectCode: httpx.CodeInvalidArgument, Note: "alg HS256 (symmetric) must be rejected; only ES256 is allowed"})
	}

	// alg none: header.payload. (empty signature)
	nonePl, _ := json.Marshal(mk("fixture-none"))
	none := base64.RawURLEncoding.EncodeToString(mustJSON(t, map[string]any{"typ": "dpop+jwt", "alg": "none", "jwk": jwkMapOf(key)})) +
		"." + base64.RawURLEncoding.EncodeToString(nonePl) + "."
	add("proof-bad-alg-none.json", dpopFixture{Proof: none, Method: fixtureMethod, HTU: fixtureURL, Iat: fixtureIat, ExpectCode: httpx.CodeInvalidArgument, Note: "alg none must be rejected"})

	if p, err := buildFixtureProof(key, mk("fixture-bad-typ"), nil, jose.ES256, "JWT"); err == nil {
		add("proof-bad-typ.json", dpopFixture{Proof: p, Method: fixtureMethod, HTU: fixtureURL, Iat: fixtureIat, ExpectCode: httpx.CodeInvalidArgument, Note: "typ must be dpop+jwt"})
	}

	badHTM := mk("fixture-bad-htm")
	badHTM.HTM = "GET"
	if p, err := buildFixtureProof(key, badHTM, nil, jose.ES256, "dpop+jwt"); err == nil {
		add("proof-bad-htm.json", dpopFixture{Proof: p, Method: fixtureMethod, HTU: fixtureURL, Iat: fixtureIat, ExpectCode: httpx.CodeInvalidArgument, Note: "htm does not match the request method"})
	}

	badHTU := mk("fixture-bad-htu")
	badHTU.HTU = "https://evil.example/api/v1/enrollments/poll"
	if p, err := buildFixtureProof(key, badHTU, nil, jose.ES256, "dpop+jwt"); err == nil {
		add("proof-bad-htu.json", dpopFixture{Proof: p, Method: fixtureMethod, HTU: fixtureURL, Iat: fixtureIat, ExpectCode: httpx.CodeInvalidArgument, Note: "htu does not match the request URL"})
	}

	badIat := mk("fixture-bad-iat")
	badIat.Iat = fixtureIat + 120
	if p, err := buildFixtureProof(key, badIat, nil, jose.ES256, "dpop+jwt"); err == nil {
		add("proof-bad-iat.json", dpopFixture{Proof: p, Method: fixtureMethod, HTU: fixtureURL, Iat: fixtureIat, ExpectCode: httpx.CodeInvalidArgument, Note: "iat outside the allowed skew window"})
	}

	noJTI := mk("fixture-jti")
	noJTI.JTI = ""
	if p, err := buildFixtureProof(key, noJTI, nil, jose.ES256, "dpop+jwt"); err == nil {
		add("proof-bad-jti-empty.json", dpopFixture{Proof: p, Method: fixtureMethod, HTU: fixtureURL, Iat: fixtureIat, ExpectCode: httpx.CodeInvalidArgument, Note: "jti must be present (1-64 chars)"})
	}

	longJTI := mk("fixture-jti-long")
	longJTI.JTI = strings.Repeat("z", 65)
	if p, err := buildFixtureProof(key, longJTI, nil, jose.ES256, "dpop+jwt"); err == nil {
		add("proof-bad-jti-long.json", dpopFixture{Proof: p, Method: fixtureMethod, HTU: fixtureURL, Iat: fixtureIat, ExpectCode: httpx.CodeInvalidArgument, Note: "jti longer than 64 chars"})
	}

	privJWK := jwkMapOf(key)
	privJWK["d"] = base64.RawURLEncoding.EncodeToString(pad32(key.D.Bytes()))
	if p, err := buildFixtureProof(key, mk("fixture-priv-jwk"), privJWK, jose.ES256, "dpop+jwt"); err == nil {
		add("proof-bad-jwk-private.json", dpopFixture{Proof: p, Method: fixtureMethod, HTU: fixtureURL, Iat: fixtureIat, ExpectCode: httpx.CodeInvalidArgument, Note: "jwk header must be a public P-256 key (no private part d)"})
	}

	c384 := elliptic.P384()
	k384 := &ecdsa.PrivateKey{Curve: c384, D: big.NewInt(7)}
	k384.X, k384.Y = c384.ScalarBaseMult(big.NewInt(7).Bytes())
	p384JWK := map[string]string{
		"kty": "EC", "crv": "P-384",
		"x": base64.RawURLEncoding.EncodeToString(k384.X.FillBytes(make([]byte, 48))),
		"y": base64.RawURLEncoding.EncodeToString(k384.Y.FillBytes(make([]byte, 48))),
	}
	if p, err := buildFixtureProof(key, mk("fixture-p384"), p384JWK, jose.ES256, "dpop+jwt"); err == nil {
		add("proof-bad-jwk-crv.json", dpopFixture{Proof: p, Method: fixtureMethod, HTU: fixtureURL, Iat: fixtureIat, ExpectCode: httpx.CodeInvalidArgument, Note: "jwk header crv must be P-256"})
	}

	if p, err := buildFixtureProof(key, mk("fixture-missing-ath"), nil, jose.ES256, "dpop+jwt"); err == nil {
		add("proof-missing-ath.json", dpopFixture{Proof: p, Method: fixtureMethod, HTU: fixtureURL, Iat: fixtureIat, AccessToken: fixtureToken, ExpectCode: httpx.CodeInvalidArgument, Note: "accessToken presented without ath"})
	}

	badATH := mk("fixture-bad-ath")
	badATH.Ath = athOf("smush_dat_sometothertoken")
	if p, err := buildFixtureProof(key, badATH, nil, jose.ES256, "dpop+jwt"); err == nil {
		add("proof-bad-ath.json", dpopFixture{Proof: p, Method: fixtureMethod, HTU: fixtureURL, Iat: fixtureIat, AccessToken: fixtureToken, ExpectCode: httpx.CodeInvalidArgument, Note: "ath does not hash to the presented accessToken"})
	}

	if p, err := buildFixtureProof(key, base, nil, jose.ES256, "dpop+jwt"); err == nil {
		hdr, rest, _ := strings.Cut(p, ".")
		_, sigPart, _ := strings.Cut(rest, ".")
		tampered := mk("fixture-tampered")
		forged := base64.RawURLEncoding.EncodeToString(mustJSON(t, tampered))
		add("proof-bad-signature.json", dpopFixture{Proof: hdr + "." + forged + "." + sigPart, Method: fixtureMethod, HTU: fixtureURL, Iat: fixtureIat, ExpectCode: httpx.CodeInvalidArgument, Note: "payload tampered after signing; signature must not verify"})
	}

	// Server nonce fixtures (RFC 9449 §5.2 / §8). The nonce is derived from the fixed
	// test secret, so it is reproducible; see protocol/fixtures/dpop/README.md.
	nm := NewNonceManager(fixtureNonceSecret())
	at := time.Unix(fixtureIat, 0).UTC()
	live := nm.Current(at)
	prev := nm.Previous(at)
	stale := nm.Current(windowStart(nonceWindowOf(at) - 3))

	withNonce := mk("fixture-valid-nonce")
	withNonce.Nonce = live
	if p, err := buildFixtureProof(key, withNonce, nil, jose.ES256, "dpop+jwt"); err == nil {
		add("proof-valid-nonce.json", dpopFixture{Proof: p, Method: fixtureMethod, HTU: fixtureURL, Iat: fixtureIat, ServerNonce: live, ExpectedThumbprint: tp, Note: "valid proof carrying the current server nonce"})
	}

	withPrev := mk("fixture-previous-nonce")
	withPrev.Nonce = prev
	if p, err := buildFixtureProof(key, withPrev, nil, jose.ES256, "dpop+jwt"); err == nil {
		add("proof-previous-nonce.json", dpopFixture{Proof: p, Method: fixtureMethod, HTU: fixtureURL, Iat: fixtureIat, ServerNonce: prev, ExpectedThumbprint: tp, Note: "valid: the previous window's nonce is accepted during a rotation"})
	}

	withStale := mk("fixture-bad-nonce")
	withStale.Nonce = stale
	if p, err := buildFixtureProof(key, withStale, nil, jose.ES256, "dpop+jwt"); err == nil {
		add("proof-bad-nonce.json", dpopFixture{Proof: p, Method: fixtureMethod, HTU: fixtureURL, Iat: fixtureIat, ServerNonce: stale, ExpectCode: httpx.CodeUnauthenticated, Note: "nonce from three windows back: stale, must yield a use_dpop_nonce challenge"})
	}

	if p, err := buildFixtureProof(key, mk("fixture-missing-nonce"), nil, jose.ES256, "dpop+jwt"); err == nil {
		add("proof-missing-nonce.json", dpopFixture{Proof: p, Method: fixtureMethod, HTU: fixtureURL, Iat: fixtureIat, RequireNonce: true, ExpectCode: httpx.CodeUnauthenticated, Note: "no nonce claim while the server requires one: 401 use_dpop_nonce"})
	}

	if err := os.MkdirAll(dpopFixturesDir, 0755); err != nil {
		t.Fatal(err)
	}
	for _, nf := range out {
		b, err := json.MarshalIndent(nf.f, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dpopFixturesDir, nf.name), append(b, '\n'), 0644); err != nil {
			t.Fatal(err)
		}
	}
}

// TestDPoPFixtures verifies every golden DPoP fixture in protocol/fixtures/dpop.
// Set SMUSH_GENERATE_DPOP_FIXTURES=1 to regenerate the fixed-key fixtures.
func TestDPoPFixtures(t *testing.T) {
	ctx := context.Background()
	var names []string
	if os.Getenv("SMUSH_GENERATE_DPOP_FIXTURES") == "1" {
		genDPoPFixtures(t)
	}
	entries, err := os.ReadDir(dpopFixturesDir)
	if err != nil || !fixturesPresent(entries) {
		t.Fatalf("DPoP fixtures missing: %v", err)
	}
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".json") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	if len(names) < 10 {
		t.Fatalf("expected at least 10 fixtures, found %d", len(names))
	}
	for _, name := range names {
		name := name
		t.Run(name, func(t *testing.T) {
			b, err := os.ReadFile(filepath.Join(dpopFixturesDir, name))
			if err != nil {
				t.Fatal(err)
			}
			var f dpopFixture
			if err := json.Unmarshal(b, &f); err != nil {
				t.Fatal(err)
			}
			db := testutil.DB(t)
			now := time.Unix(f.Iat, 0).UTC()
			nm := NewNonceManager(fixtureNonceSecret())
			tp, err := VerifyProofWithNonce(ctx, db, now, IatSkew, nm, f.RequireNonce, f.Proof, f.Method, f.HTU, f.AccessToken)
			if f.ExpectCode == "" {
				if err != nil {
					t.Fatalf("fixture should verify: %v", err)
				}
				if f.ExpectedThumbprint != "" && tp != f.ExpectedThumbprint {
					t.Fatalf("thumbprint = %q, want %q", tp, f.ExpectedThumbprint)
				}
			} else {
				if err == nil || problemCode(t, err) != f.ExpectCode {
					t.Fatalf("want code %s, got %v", f.ExpectCode, err)
				}
			}
		})
	}
}

func fixturesPresent(entries []os.DirEntry) bool {
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".json") {
			return true
		}
	}
	return false
}
