// Package devices implements device records, DPoP proof verification (RFC 9449
// restricted first-party profile, ADR-0006), key-bound access/refresh tokens and
// revocation (SMUSH_IMPLEMENTATION_SPEC.md A-01, A-02, AC-03, S-03).
package devices

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/dbirks/smush/internal/httpx"

	"github.com/go-jose/go-jose/v4"
)

// IatSkew is the default bound for proof iat claims (RFC 9449 bounded skew).
const IatSkew = 60 * time.Second

// NonceHeader is the HTTP header the server uses to issue a DPoP nonce and that a
// client must echo in the proof's nonce claim (RFC 9449 §5.2, draft-ietf-oauth-dpop
// server nonces).
const NonceHeader = "DPoP-Nonce"

// NonceError is the sub-error signalled with a 401 when a proof must carry a fresh
// server nonce (RFC 9449 §5.2 error=use_dpop_nonce). It is carried in
// Problem.Details["error"] and in the WWW-Authenticate header of the challenge.
const NonceError = "use_dpop_nonce"

// NonceRotation is how often the server rotates its DPoP nonce. A proof is accepted
// while it carries the current nonce or the one from the preceding window, so clients
// racing a rotation still work and a stolen nonce is useless after two windows.
const NonceRotation = 5 * time.Minute

// nonceDetailsKey is the Problem.Details key holding the nonce to retry with.
const nonceDetailsKey = "dpopNonce"

const nonceLabel = "smush-dpop-nonce"

// NonceManager issues and checks time-rotated server DPoP nonces. Nonces are
// derived, not stored: nonce = base64url(HMAC-SHA256(secret, label || window)[0:16]),
// where window is the 5-minute bucket of the current time. A deployment with several
// server processes must give them the same secret (see NewNonceManager) so a nonce
// issued by one process validates in another.
type NonceManager struct {
	secret []byte
	window time.Duration
}

// NewNonceManager returns a manager deriving nonces from secret. A nil or short
// secret is replaced by freshly random bytes, which is fine for a single process but
// means nonces change on restart and do not span processes.
func NewNonceManager(secret []byte) *NonceManager {
	if len(secret) < 16 {
		secret = make([]byte, 32)
		if _, err := rand.Read(secret); err != nil {
			panic(fmt.Sprintf("devices: nonce secret: %v", err))
		}
	}
	return &NonceManager{secret: append([]byte{}, secret...), window: NonceRotation}
}

// Window is the rotation interval.
func (m *NonceManager) Window() time.Duration { return m.window }

// windowOf is the rotation bucket index for now.
func (m *NonceManager) windowOf(now time.Time) int64 {
	return now.UTC().Unix() / int64(m.window.Seconds())
}

func (m *NonceManager) derive(window int64) string {
	mac := hmac.New(sha256.New, m.secret)
	fmt.Fprintf(mac, "%s %d", nonceLabel, window)
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil)[:16])
}

// Current returns the nonce for now's rotation window. It is the nonce a client must
// use on its next attempt and the one sent in DPoP-Nonce with a challenge.
func (m *NonceManager) Current(now time.Time) string { return m.derive(m.windowOf(now)) }

// Previous returns the nonce of the preceding window, still accepted during a
// rotation.
func (m *NonceManager) Previous(now time.Time) string { return m.derive(m.windowOf(now) - 1) }

// Accepts reports whether nonce is the current or the previous nonce.
func (m *NonceManager) Accepts(nonce string, now time.Time) bool {
	if nonce == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(nonce), []byte(m.Current(now))) == 1 ||
		subtle.ConstantTimeCompare([]byte(nonce), []byte(m.Previous(now))) == 1
}

// NonceChallengeError is returned when a proof must carry a server nonce: the proof
// had none, or one that is stale or forged. err is a 401 problem whose details carry
// SubError use_dpop_nonce; the accompanying Nonce is the value to retry with and the
// value the server publishes in the DPoP-Nonce header.
type NonceChallengeError struct {
	Err   *httpx.Problem
	Nonce string
}

func (e *NonceChallengeError) Error() string { return e.Err.Error() }

// Unwrap exposes the underlying problem to errors.As/errors.Is.
func (e *NonceChallengeError) Unwrap() error { return e.Err }

// nonceChallenge builds the use_dpop_nonce problem (HTTP 401) carrying nonce.
func nonceChallenge(nm *NonceManager, now time.Time, msg string, args ...any) *NonceChallengeError {
	p := httpx.Errorf(httpx.CodeUnauthenticated, msg, args...)
	p.Details = map[string]any{"error": NonceError, nonceDetailsKey: nm.Current(now)}
	return &NonceChallengeError{Err: p, Nonce: nm.Current(now)}
}

// NonceChallenge returns the nonce a client should retry with when err is a
// use_dpop_nonce challenge returned by proof verification.
func NonceChallenge(err error) (string, bool) {
	var ce *NonceChallengeError
	if errors.As(err, &ce) && ce.Nonce != "" {
		return ce.Nonce, true
	}
	var p *httpx.Problem
	if errors.As(err, &p) && p != nil {
		if sub, _ := p.Details["error"].(string); sub == NonceError {
			if n, ok := p.Details[nonceDetailsKey].(string); ok && n != "" {
				return n, true
			}
		}
	}
	return "", false
}

// SetNonceHeader copies the nonce of a use_dpop_nonce challenge into the DPoP-Nonce
// response header (and the matching WWW-Authenticate sub-error), and reports whether
// it did. Handlers and auth middleware call it before writing the problem, so the
// client learns the nonce it must sign the next proof with.
func SetNonceHeader(w http.ResponseWriter, err error) bool {
	nonce, ok := NonceChallenge(err)
	if !ok || w == nil {
		return false
	}
	w.Header().Set(NonceHeader, nonce)
	w.Header().Add("WWW-Authenticate", "DPoP error=\""+NonceError+"\"")
	return true
}

// DPoP is a server-side DPoP verifier with the rotating server nonce policy: proofs
// are verified against db and, when RequireNonce is set, must carry the current or the
// previous server nonce. Zero value is not usable; call NewDPoP. A deployment that
// runs several server processes should give every verifier the same nonce secret.
type DPoP struct {
	db  *sql.DB
	now func() time.Time

	// IatSkew bounds proof iat claims; default IatSkew.
	IatSkew time.Duration
	// Nonces issues and checks server nonces; never nil after NewDPoP.
	Nonces *NonceManager
	// RequireNonce rejects proofs that carry no server nonce with 401
	// use_dpop_nonce. When false a proof without a nonce still verifies (the first
	// request of a client that has never seen a nonce, and the enrollment poll), but
	// a proof carrying a stale or forged nonce is always rejected.
	RequireNonce bool
	// TrustProxy lets RequestURL honour X-Forwarded-Proto.
	TrustProxy bool
}

// NewDPoP returns a verifier over db with the injected clock and a random nonce
// secret.
func NewDPoP(db *sql.DB, now func() time.Time) *DPoP {
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	return &DPoP{db: db, now: now, IatSkew: IatSkew, Nonces: NewNonceManager(nil)}
}

// NewDPoPWithSecret is NewDPoP with an explicit nonce secret (32 bytes from the
// server key material), so every process of one deployment derives the same nonces.
func NewDPoPWithSecret(db *sql.DB, now func() time.Time, secret []byte) *DPoP {
	d := NewDPoP(db, now)
	d.Nonces = NewNonceManager(secret)
	return d
}

// CurrentNonce is the nonce clients must sign with now; it is what Challenge and
// VerifyRequest publish in DPoP-Nonce.
func (d *DPoP) CurrentNonce() string { return d.Nonces.Current(d.now().UTC()) }

// Challenge answers a request with a use_dpop_nonce problem: it writes DPoP-Nonce (and
// the matching WWW-Authenticate sub-error) on w and returns the 401 problem, which the
// caller hands to httpx.WriteProblem. This is the answer to a first request from a
// client that has never seen a nonce.
func (d *DPoP) Challenge(w http.ResponseWriter) *httpx.Problem {
	ch := nonceChallenge(d.Nonces, d.now().UTC(), "DPoP proof must carry a server nonce")
	_ = SetNonceHeader(w, ch)
	return ch.Err
}

// VerifyRequest verifies the DPoP proof header of r under the nonce policy, using
// method/URL from the request and accessToken for the ath binding ("" for token and
// enrollment requests). A missing or stale nonce publishes DPoP-Nonce on w and returns
// the 401 use_dpop_nonce problem, so a conforming client can retry once with the new
// nonce. On success it returns the RFC 7638 thumbprint of the proof key.
func (d *DPoP) VerifyRequest(w http.ResponseWriter, r *http.Request, accessToken string) (string, error) {
	thumbprint, err := VerifyProofWithNonce(r.Context(), d.db, d.now().UTC(), d.IatSkew, d.Nonces, d.RequireNonce,
		r.Header.Get("DPoP"), r.Method, RequestURL(r, d.TrustProxy), accessToken)
	if err != nil {
		_ = SetNonceHeader(w, err)
		var ce *NonceChallengeError
		if errors.As(err, &ce) {
			return "", ce.Err
		}
		return "", err
	}
	return thumbprint, nil
}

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
	// Nonce is the optional server nonce (RFC 9449 §8). Enforced when the service
	// requires nonces; always validated when the proof carries one.
	Nonce string `json:"nonce,omitempty"`
}

// VerifyProof validates a DPoP proof JWS (RFC 9449 restricted first-party profile,
// ADR-0006; ES256 only, no full OAuth compliance):
//
//	header: typ "dpop+jwt", alg ES256 (none/HS*/RS* rejected), public P-256 jwk header
//	claims: jti non-empty, <=64 chars and not replayed; htm == method; htu ==
//	        the request URL after NormalizeHTU (absolute http(s), scheme+host
//	        lowercased, default port dropped, unreserved-char percent-escapes
//	        decoded, query/fragment stripped); iat within the skew of now; ath
//	        == base64url(sha256(accessToken)) when accessToken != "" and absent
//	        otherwise
//
// Returns the RFC 7638 thumbprint of the proof key. A replayed jti returns a DENIED
// problem. Server nonces are not enforced here; see VerifyProofWithNonce.
func VerifyProof(ctx context.Context, db *sql.DB, now time.Time, proof, method, htu, accessToken string) (string, error) {
	return verifyProofNonced(ctx, db, now, IatSkew, nil, false, proof, method, htu, accessToken)
}

// VerifyProofWithNonce verifies a proof like VerifyProof and additionally applies the
// server nonce policy:
//
//   - nonces == nil: the nonce claim is ignored;
//   - nonces != nil and require: the proof must carry the current or previous nonce;
//     a missing, stale or forged one returns a *NonceChallengeError (401 problem,
//     details error=use_dpop_nonce) whose Nonce is the value to retry with;
//   - nonces != nil and not require: a proof without a nonce still verifies, but a
//     proof that carries one must carry a live one, so clients that adopted nonces
//     cannot be replayed with an old one.
func VerifyProofWithNonce(ctx context.Context, db *sql.DB, now time.Time, skew time.Duration, nonces *NonceManager, require bool, proof, method, htu, accessToken string) (string, error) {
	return verifyProofNonced(ctx, db, now, skew, nonces, require, proof, method, htu, accessToken)
}

// verifyProof is the internal no-nonce-policy entry point used by the service methods
// that predate server nonces.
func verifyProof(ctx context.Context, db *sql.DB, now time.Time, skew time.Duration, proof, method, htu, accessToken string) (string, error) {
	return verifyProofNonced(ctx, db, now, skew, nil, false, proof, method, htu, accessToken)
}

// verifyProofNonced verifies the proof (header, signature, claims, nonce) and
// then admits its jti to the replay store (duplicate jti => DENIED, full store
// => UNAVAILABLE). It is the default entry point for routes with no state to
// check before the proof is consumed.
func verifyProofNonced(ctx context.Context, db *sql.DB, now time.Time, skew time.Duration, nonces *NonceManager, require bool, proof, method, htu, accessToken string) (string, error) {
	thumbprint, jti, err := verifyProofCore(now, skew, nonces, require, proof, method, htu, accessToken)
	if err != nil {
		return "", err
	}
	if err := admitJTI(ctx, db, now, jti, jtiStoreCap); err != nil {
		return "", err
	}
	return thumbprint, nil
}

// verifyProofCore verifies a DPoP proof — header allowlist, signature, JWK,
// claims (jti, iat, htm, htu, ath) and the nonce policy — WITHOUT touching the
// database: no replay-store read or write. It returns the proof key's
// thumbprint and the jti so the caller can admit it (admitJTI) once any
// surrounding state has been validated; the refresh route uses this split to
// authenticate the refresh token and its key binding before the jti is
// admitted, so an invalid token writes nothing (M3-001). Invalid proofs fail
// before any jti is recorded.
func verifyProofCore(now time.Time, skew time.Duration, nonces *NonceManager, require bool, proof, method, htu, accessToken string) (thumbprint, jti string, err error) {
	if strings.TrimSpace(proof) == "" {
		return "", "", httpx.Errorf(httpx.CodeInvalidArgument, "missing DPoP proof")
	}
	// Parse with an ES256-only allowlist: alg none, HS* and RS* are rejected here.
	jws, err := jose.ParseSignedCompact(proof, []jose.SignatureAlgorithm{jose.ES256})
	if err != nil {
		return "", "", httpx.Errorf(httpx.CodeInvalidArgument, "invalid DPoP proof: %v", err)
	}
	if len(jws.Signatures) != 1 {
		return "", "", httpx.Errorf(httpx.CodeInvalidArgument, "invalid DPoP proof: expected exactly one signature")
	}

	// Re-parse the protected header strictly (go-jose would accept a private jwk).
	protectedB64, _, ok := strings.Cut(proof, ".")
	if !ok {
		return "", "", httpx.Errorf(httpx.CodeInvalidArgument, "invalid DPoP proof: not compact serialization")
	}
	rawProtected, err := base64.RawURLEncoding.DecodeString(protectedB64)
	if err != nil {
		return "", "", httpx.Errorf(httpx.CodeInvalidArgument, "invalid DPoP proof header")
	}
	var hdr struct {
		Alg string          `json:"alg"`
		Typ string          `json:"typ"`
		Jwk json.RawMessage `json:"jwk"`
	}
	if err := json.Unmarshal(rawProtected, &hdr); err != nil {
		return "", "", httpx.Errorf(httpx.CodeInvalidArgument, "invalid DPoP proof header")
	}
	if hdr.Alg != "ES256" {
		return "", "", httpx.Errorf(httpx.CodeInvalidArgument, "unsupported DPoP proof algorithm")
	}
	if hdr.Typ != dpopTyp {
		return "", "", httpx.Errorf(httpx.CodeInvalidArgument, "DPoP proof typ must be dpop+jwt")
	}
	if len(hdr.Jwk) == 0 {
		return "", "", httpx.Errorf(httpx.CodeInvalidArgument, "DPoP proof missing jwk header")
	}
	pub, thumbprint, err := parsePublicP256(hdr.Jwk)
	if err != nil {
		return "", "", err
	}

	payload, err := jws.Verify(pub)
	if err != nil {
		return "", "", httpx.Errorf(httpx.CodeInvalidArgument, "invalid DPoP proof signature: %v", err)
	}
	var claims dpopClaims
	if err := json.Unmarshal(payload, &claims); err != nil {
		return "", "", httpx.Errorf(httpx.CodeInvalidArgument, "invalid DPoP proof claims")
	}

	// jti: present, bounded; uniqueness (replay) is enforced by admitJTI.
	if claims.JTI == "" || len(claims.JTI) > 64 {
		return "", "", httpx.Errorf(httpx.CodeInvalidArgument, "DPoP proof jti must be 1-64 characters")
	}

	// iat: numeric date within the skew window.
	iat, err := claims.Iat.Int64()
	if err != nil {
		f, ferr := claims.Iat.Float64()
		if ferr != nil || f != float64(int64(f)) {
			return "", "", httpx.Errorf(httpx.CodeInvalidArgument, "DPoP proof iat must be a numeric date")
		}
		iat = int64(f)
	}
	iatTime := time.Unix(iat, 0).UTC()
	if d := now.Sub(iatTime); d > skew || d < -skew {
		return "", "", httpx.Errorf(httpx.CodeInvalidArgument, "DPoP proof iat outside allowed skew")
	}

	// htm: exact method match.
	if claims.HTM != method {
		return "", "", httpx.Errorf(httpx.CodeInvalidArgument, "DPoP proof htm does not match request method")
	}

	// htu: compared after normalisation (M3-004); both the proof claim and the
	// request URL go through the same function so equivalent URL forms match.
	expected, err := NormalizeHTU(htu)
	if err != nil {
		return "", "", fmt.Errorf("devices: normalise request URL: %w", err)
	}
	got, err := NormalizeHTU(claims.HTU)
	if err != nil {
		return "", "", httpx.Errorf(httpx.CodeInvalidArgument, "DPoP proof htu must be an absolute http(s) URL")
	}
	if got != expected {
		return "", "", httpx.Errorf(httpx.CodeInvalidArgument, "DPoP proof htu does not match request URL")
	}

	// ath: required exactly when an access token is presented.
	if accessToken != "" {
		if claims.Ath == "" {
			return "", "", httpx.Errorf(httpx.CodeInvalidArgument, "DPoP proof missing ath")
		}
		expectedAth := athHash(accessToken)
		if subtle.ConstantTimeCompare([]byte(claims.Ath), []byte(expectedAth)) != 1 {
			return "", "", httpx.Errorf(httpx.CodeInvalidArgument, "DPoP proof ath does not match access token")
		}
	} else if claims.Ath != "" {
		return "", "", httpx.Errorf(httpx.CodeInvalidArgument, "DPoP proof must not carry ath for a token request")
	}

	// Server nonce: enforced when required, and always checked when present.
	if nonces != nil {
		if claims.Nonce == "" {
			if require {
				return "", "", nonceChallenge(nonces, now, "DPoP proof missing server nonce")
			}
		} else if !nonces.Accepts(claims.Nonce, now) {
			return "", "", nonceChallenge(nonces, now, "DPoP proof server nonce is stale or invalid")
		}
	}
	return thumbprint, claims.JTI, nil
}

// NormalizeHTU normalises an absolute http(s) URL for DPoP htu comparison
// (RFC 9449 §4.1; case and percent normalisation per RFC 3986 §6.2). Both
// sides of the comparison — the proof's htu claim and the request URL — are
// passed through this function before they are compared:
//
//   - the input must be an absolute http:// or https:// URL with a host;
//     anything else is an error;
//   - scheme and host are lowercased (RFC 3986 §6.2.2.1);
//   - the default port is dropped (80 for http, 443 for https); any other port
//     is significant and kept;
//   - the path keeps its significant bytes and its trailing slash; only
//     percent-escapes of unreserved characters (RFC 3986 §2.3) are decoded
//     (§6.2.2.2), e.g. %7E becomes ~, while %2F, %20 etc. stay escaped;
//   - query and fragment are stripped.
//
// It returns the canonical "scheme://host/path" form.
func NormalizeHTU(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || !u.IsAbs() {
		return "", fmt.Errorf("not an absolute URL")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", fmt.Errorf("scheme %q is not http or https", u.Scheme)
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return "", fmt.Errorf("missing host")
	}
	if strings.Contains(host, ":") { // IPv6 literal: re-add the brackets
		host = "[" + host + "]"
	}
	if port := u.Port(); port != "" {
		if !(scheme == "https" && port == "443") && !(scheme == "http" && port == "80") {
			host += ":" + port
		}
	}
	return scheme + "://" + host + htuDecodeUnreserved(u.EscapedPath()), nil
}

// htuDecodeUnreserved applies RFC 3986 §6.2.2.2 percent-decoding to a
// percent-encoded path: only escapes of unreserved characters (§2.3: ALPHA /
// DIGIT / "-" / "." / "_" / "~") are decoded; every other byte — including the
// % and the hex digits of escapes of reserved characters — is preserved.
func htuDecodeUnreserved(p string) string {
	var b strings.Builder
	b.Grow(len(p))
	for i := 0; i < len(p); {
		if p[i] == '%' && i+2 < len(p) {
			dec, err := hex.DecodeString(p[i+1 : i+3])
			if err == nil && htuUnreserved(dec[0]) {
				b.WriteByte(dec[0])
				i += 3
				continue
			}
		}
		b.WriteByte(p[i])
		i++
	}
	return b.String()
}

// htuUnreserved reports whether b is an RFC 3986 §2.3 unreserved character.
func htuUnreserved(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') ||
		b == '-' || b == '.' || b == '_' || b == '~'
}

// athHash is base64url(sha256(accessToken)) without padding (RFC 9449 §4.1).
func athHash(accessToken string) string {
	sum := sha256.Sum256([]byte(accessToken))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// RequestURL reconstructs the DPoP htu from a request: scheme://host/path without
// query or fragment, as received (normalisation happens in VerifyProof via
// NormalizeHTU, applied to both sides of the comparison). The scheme comes from
// r.TLS; X-Forwarded-Proto is honoured only when trustProxy is set (never trust
// the header directly).
//
// The path is taken in its escaped form (r.URL.EscapedPath(), i.e. RawPath when
// the server recorded a non-canonical escaping): an escaped reserved character
// such as %2F is significant and must reach NormalizeHTU still escaped
// (docs/ARCHITECTURE.md §"DPoP htu"), otherwise a proof bound to
// /a%2Fb would be compared against the decoded /a/b and rejected.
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
	path := r.URL.EscapedPath()
	if path == "" {
		path = "/"
	}
	return scheme + "://" + host + path
}
