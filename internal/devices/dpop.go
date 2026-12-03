// Package devices implements device records, DPoP proof verification (RFC 9449
// restricted first-party profile, ADR-0006), key-bound access/refresh tokens and
// revocation (SMUSH_IMPLEMENTATION_SPEC.md A-01, A-02, AC-03, S-03).
package devices

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"strings"
	"time"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/store"

	"github.com/go-jose/go-jose/v4"
)

// IatSkew is the default bound for proof iat claims (RFC 9449 bounded skew).
const IatSkew = 60 * time.Second

// jtiTTL is how long a DPoP jti stays in the replay cache before PurgeJTI may drop it.
const jtiTTL = 5 * time.Minute

const dpopTyp = "dpop+jwt"

// ThumbprintEC returns the RFC 7638 SHA-256 thumbprint (base64url, unpadded) of an
// EC P-256 public key from its base64url x/y coordinates. The canonical JSON member
// order is fixed: crv, kty, x, y.
func ThumbprintEC(x, y string) (string, error) {
	for _, name := range []string{"x", "y"} {
		v := x
		if name == "y" {
			v = y
		}
		if len(v) < 2 {
			return "", httpx.Errorf(httpx.CodeInvalidArgument, "JWK %s is missing", name)
		}
		if _, err := base64.RawURLEncoding.DecodeString(v); err != nil {
			return "", httpx.Errorf(httpx.CodeInvalidArgument, "JWK %s is not base64url: %v", name, err)
		}
	}
	sum := sha256.Sum256([]byte(fmt.Sprintf(`{"crv":"P-256","kty":"EC","x":"%s","y":"%s"}`, x, y)))
	return base64.RawURLEncoding.EncodeToString(sum[:]), nil
}

// p256JWK is the strict public P-256 JWK shape. DisallowUnknownFields rejects any
// private part (d) or other parameter, so only public keys parse.
type p256JWK struct {
	Kty string `json:"kty"`
	Crv string `json:"crv"`
	X   string `json:"x"`
	Y   string `json:"y"`
}

// parsePublicP256 strictly parses a public EC P-256 JWK and returns the Go key and
// its RFC 7638 thumbprint.
func parsePublicP256(raw json.RawMessage) (*ecdsa.PublicKey, string, error) {
	var k p256JWK
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&k); err != nil {
		return nil, "", httpx.Errorf(httpx.CodeInvalidArgument, "invalid JWK: %v", err)
	}
	if k.Kty != "EC" {
		return nil, "", httpx.Errorf(httpx.CodeInvalidArgument, "JWK kty must be EC")
	}
	if k.Crv != "P-256" {
		return nil, "", httpx.Errorf(httpx.CodeInvalidArgument, "JWK crv must be P-256")
	}
	xb, err := base64.RawURLEncoding.DecodeString(k.X)
	if err != nil || len(xb) != 32 {
		return nil, "", httpx.Errorf(httpx.CodeInvalidArgument, "JWK x must be 32 bytes base64url")
	}
	yb, err := base64.RawURLEncoding.DecodeString(k.Y)
	if err != nil || len(yb) != 32 {
		return nil, "", httpx.Errorf(httpx.CodeInvalidArgument, "JWK y must be 32 bytes base64url")
	}
	pub := &ecdsa.PublicKey{
		Curve: elliptic.P256(),
		X:     new(big.Int).SetBytes(xb),
		Y:     new(big.Int).SetBytes(yb),
	}
	if !pub.Curve.IsOnCurve(pub.X, pub.Y) {
		return nil, "", httpx.Errorf(httpx.CodeInvalidArgument, "JWK point is not on the P-256 curve")
	}
	tp, err := ThumbprintEC(k.X, k.Y)
	if err != nil {
		return nil, "", err
	}
	return pub, tp, nil
}

type dpopClaims struct {
	JTI string      `json:"jti"`
	HTM string      `json:"htm"`
	HTU string      `json:"htu"`
	Iat json.Number `json:"iat"`
	Ath string      `json:"ath"`
}

// VerifyProof validates a DPoP proof JWS (RFC 9449 restricted first-party profile,
// ADR-0006; ES256 only, no full OAuth compliance):
//
//	header: typ "dpop+jwt", alg ES256 (none/HS*/RS* rejected), public P-256 jwk header
//	claims: jti non-empty, <=64 chars and not replayed; htm == method; htu ==
//	        scheme://host/path (query and fragment ignored, compared normalised);
//	        iat within the skew of now; ath == base64url(sha256(accessToken)) when
//	        accessToken != "" and absent otherwise
//
// Returns the RFC 7638 thumbprint of the proof key. A replayed jti returns a DENIED
// problem.
func VerifyProof(ctx context.Context, db *sql.DB, now time.Time, proof, method, htu, accessToken string) (string, error) {
	return verifyProof(ctx, db, now, IatSkew, proof, method, htu, accessToken)
}

func verifyProof(ctx context.Context, db *sql.DB, now time.Time, skew time.Duration, proof, method, htu, accessToken string) (string, error) {
	if strings.TrimSpace(proof) == "" {
		return "", httpx.Errorf(httpx.CodeInvalidArgument, "missing DPoP proof")
	}
	// Parse with an ES256-only allowlist: alg none, HS* and RS* are rejected here.
	jws, err := jose.ParseSignedCompact(proof, []jose.SignatureAlgorithm{jose.ES256})
	if err != nil {
		return "", httpx.Errorf(httpx.CodeInvalidArgument, "invalid DPoP proof: %v", err)
	}
	if len(jws.Signatures) != 1 {
		return "", httpx.Errorf(httpx.CodeInvalidArgument, "invalid DPoP proof: expected exactly one signature")
	}

	// Re-parse the protected header strictly (go-jose would accept a private jwk).
	protectedB64, _, ok := strings.Cut(proof, ".")
	if !ok {
		return "", httpx.Errorf(httpx.CodeInvalidArgument, "invalid DPoP proof: not compact serialization")
	}
	rawProtected, err := base64.RawURLEncoding.DecodeString(protectedB64)
	if err != nil {
		return "", httpx.Errorf(httpx.CodeInvalidArgument, "invalid DPoP proof header")
	}
	var hdr struct {
		Alg string          `json:"alg"`
		Typ string          `json:"typ"`
		Jwk json.RawMessage `json:"jwk"`
	}
	if err := json.Unmarshal(rawProtected, &hdr); err != nil {
		return "", httpx.Errorf(httpx.CodeInvalidArgument, "invalid DPoP proof header")
	}
	if hdr.Alg != "ES256" {
		return "", httpx.Errorf(httpx.CodeInvalidArgument, "unsupported DPoP proof algorithm")
	}
	if hdr.Typ != dpopTyp {
		return "", httpx.Errorf(httpx.CodeInvalidArgument, "DPoP proof typ must be dpop+jwt")
	}
	if len(hdr.Jwk) == 0 {
		return "", httpx.Errorf(httpx.CodeInvalidArgument, "DPoP proof missing jwk header")
	}
	pub, thumbprint, err := parsePublicP256(hdr.Jwk)
	if err != nil {
		return "", err
	}

	payload, err := jws.Verify(pub)
	if err != nil {
		return "", httpx.Errorf(httpx.CodeInvalidArgument, "invalid DPoP proof signature: %v", err)
	}
	var claims dpopClaims
	if err := json.Unmarshal(payload, &claims); err != nil {
		return "", httpx.Errorf(httpx.CodeInvalidArgument, "invalid DPoP proof claims")
	}

	// jti: present, bounded, unique (replay cache).
	if claims.JTI == "" || len(claims.JTI) > 64 {
		return "", httpx.Errorf(httpx.CodeInvalidArgument, "DPoP proof jti must be 1-64 characters")
	}

	// iat: numeric date within the skew window.
	iat, err := claims.Iat.Int64()
	if err != nil {
		f, ferr := claims.Iat.Float64()
		if ferr != nil || f != float64(int64(f)) {
			return "", httpx.Errorf(httpx.CodeInvalidArgument, "DPoP proof iat must be a numeric date")
		}
		iat = int64(f)
	}
	iatTime := time.Unix(iat, 0).UTC()
	if d := now.Sub(iatTime); d > skew || d < -skew {
		return "", httpx.Errorf(httpx.CodeInvalidArgument, "DPoP proof iat outside allowed skew")
	}

	// htm: exact method match.
	if claims.HTM != method {
		return "", httpx.Errorf(httpx.CodeInvalidArgument, "DPoP proof htm does not match request method")
	}

	// htu: scheme://host/path, no query or fragment.
	if normalizeHTU(claims.HTU) != normalizeHTU(htu) {
		return "", httpx.Errorf(httpx.CodeInvalidArgument, "DPoP proof htu does not match request URL")
	}

	// ath: required exactly when an access token is presented.
	if accessToken != "" {
		if claims.Ath == "" {
			return "", httpx.Errorf(httpx.CodeInvalidArgument, "DPoP proof missing ath")
		}
		expected := athHash(accessToken)
		if subtle.ConstantTimeCompare([]byte(claims.Ath), []byte(expected)) != 1 {
			return "", httpx.Errorf(httpx.CodeInvalidArgument, "DPoP proof ath does not match access token")
		}
	} else if claims.Ath != "" {
		return "", httpx.Errorf(httpx.CodeInvalidArgument, "DPoP proof must not carry ath for a token request")
	}

	// Replay check: record the jti; a second use of the same jti is DENIED.
	if _, err := db.ExecContext(ctx,
		`INSERT INTO dpop_jti (jti, seen_at, expires_at) VALUES (?, ?, ?)`,
		claims.JTI, store.FormatTime(now), store.FormatTime(now.Add(jtiTTL))); err != nil {
		if isUniqueViolation(err) {
			return "", httpx.Errorf(httpx.CodeDenied, "replayed proof")
		}
		return "", fmt.Errorf("devices: record jti: %w", err)
	}
	return thumbprint, nil
}

// normalizeHTU strips the query and fragment so htu compares scheme://host/path only.
func normalizeHTU(u string) string {
	if i := strings.IndexAny(u, "?#"); i >= 0 {
		return u[:i]
	}
	return u
}

// athHash is base64url(sha256(accessToken)) without padding (RFC 9449 §4.1).
func athHash(accessToken string) string {
	sum := sha256.Sum256([]byte(accessToken))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// isUniqueViolation reports whether the driver error is a UNIQUE constraint failure
// (no portable SQLSTATE is exposed by the modernc sqlite driver error type).
func isUniqueViolation(err error) bool {
	return strings.Contains(err.Error(), "UNIQUE constraint failed")
}

// RequestURL reconstructs the DPoP htu from a request: scheme://host/path without
// query or fragment. The scheme comes from r.TLS; X-Forwarded-Proto is honoured only
// when trustProxy is set (never trust the header directly).
func RequestURL(r *http.Request, trustProxy bool) string {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	} else if trustProxy {
		p := strings.TrimSpace(strings.SplitN(r.Header.Get("X-Forwarded-Proto"), ",", 2)[0])
		if p == "http" || p == "https" {
			scheme = p
		}
	}
	host := r.Host
	if host == "" {
		host = "localhost"
	}
	path := r.URL.Path
	if path == "" {
		path = "/"
	}
	return scheme + "://" + host + path
}

// PurgeJTI deletes dpop_jti rows whose TTL (5 minutes) has passed.
func PurgeJTI(ctx context.Context, db *sql.DB, now time.Time) error {
	if _, err := db.ExecContext(ctx, `DELETE FROM dpop_jti WHERE expires_at <= ?`, store.FormatTime(now)); err != nil {
		return fmt.Errorf("devices: purge jti: %w", err)
	}
	return nil
}
