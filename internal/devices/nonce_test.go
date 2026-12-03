package devices

import (
	"crypto/ecdsa"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/testutil"
)

// fixtureNonceSecret is a TEST-ONLY server nonce secret: sha256 of its own public
// label. It exists so the golden DPoP nonce fixtures are reproducible; production
// nonces come from NewNonceManager's random secret or the server key material.
func fixtureNonceSecret() []byte {
	sum := sha256.Sum256([]byte("smush:test-dpop-nonce:v1:TEST ONLY"))
	return sum[:]
}

// windowStart is the instant the n-th nonce window begins, so tests can cross a
// rotation without depending on where inside a window the clock sits.
func windowStart(n int64) time.Time { return time.Unix(n*int64(NonceRotation.Seconds()), 0).UTC() }

func nonceWindowOf(t time.Time) int64 { return t.UTC().Unix() / int64(NonceRotation.Seconds()) }

func TestNonceManagerRotation(t *testing.T) {
	nm := NewNonceManager(fixtureNonceSecret())
	if nm.Window() != NonceRotation {
		t.Fatalf("window = %v, want %v", nm.Window(), NonceRotation)
	}
	base := int64(5891076) // 2026-01-02T03:00:00Z
	current := nm.Current(windowStart(base))
	previous := nm.Previous(windowStart(base))
	if current == "" || current == previous {
		t.Fatalf("current %q / previous %q must be distinct and non-empty", current, previous)
	}
	if len(current) != 22 {
		t.Fatalf("nonce %q is not 22 base64url characters", current)
	}
	if _, err := base64.RawURLEncoding.DecodeString(current); err != nil {
		t.Fatalf("nonce %q is not base64url: %v", current, err)
	}
	// Stable inside the window, including right at its end.
	for _, off := range []time.Duration{0, time.Minute, 4*time.Minute + 59*time.Second} {
		if got := nm.Current(windowStart(base).Add(off)); got != current {
			t.Fatalf("nonce changed inside the window: %q != %q", got, current)
		}
	}
	// Rotated on the next window: the new nonce is current and the old one is the
	// accepted previous nonce; two windows back is dead.
	next := windowStart(base + 1)
	if got := nm.Current(next); got == current {
		t.Fatalf("current nonce did not rotate at the window boundary")
	}
	if !nm.Accepts(current, next) {
		t.Fatalf("previous-window nonce %q must still be accepted one window later", current)
	}
	if !nm.Accepts(nm.Current(next), next) {
		t.Fatalf("current nonce must be accepted")
	}
	if nm.Accepts(current, windowStart(base+2)) {
		t.Fatalf("nonce from two windows back must be rejected")
	}
	if nm.Accepts("", next) || nm.Accepts("not-a-nonce", next) {
		t.Fatalf("empty/foreign nonces must be rejected")
	}
	// A different secret derives different nonces, so a client cannot compute them.
	other := NewNonceManager([]byte("smush:another:test-secret:xx"))
	if other.Current(next) == current {
		t.Fatal("nonces must be bound to the server secret")
	}
	// A random-secret manager never hands out the same window nonce twice.
	rnd := NewNonceManager(nil)
	if rnd.Current(next) != rnd.Current(next) {
		t.Fatal("random-secret nonces must be stable inside a window")
	}
}

// newDPoPVerifier returns a verifier with a fixed test secret, a controllable clock
// and a fresh replay table.
func newDPoPVerifier(t *testing.T, require bool) (*DPoP, *testutil.Clock, *ecdsa.PrivateKey) {
	t.Helper()
	db := testutil.DB(t)
	clk := testutil.NewClock()
	d := NewDPoPWithSecret(db, clk.Now, fixtureNonceSecret())
	d.RequireNonce = require
	key := testKey(t)
	return d, clk, key
}

// request builds the DPoP-guarded request the verifier is asked to authenticate.
func dpopRequest(t *testing.T, method, url, proof string) *http.Request {
	t.Helper()
	r := httptest.NewRequest(method, url, nil)
	if proof != "" {
		r.Header.Set("DPoP", proof)
	}
	return r
}

func nonceProof(t *testing.T, key *ecdsa.PrivateKey, jti, nonce string, now time.Time, ath string) string {
	t.Helper()
	c := proofClaims{JTI: jti, HTM: "POST", HTU: fixtureHTU, Iat: now.Unix(), Nonce: nonce, Ath: ath}
	return buildProof(t, key, c)
}

// TestDPoPNonceChallengeThenAccept is the RFC 9449 §5.2 dance: the first proof has no
// server nonce, the server answers 401 with DPoP-Nonce and error=use_dpop_nonce, and
// the client retries once with a proof carrying that nonce.
func TestDPoPNonceChallengeThenAccept(t *testing.T) {
	d, clk, key := newDPoPVerifier(t, true)
	w := httptest.NewRecorder()

	// 1. Proof without a nonce: rejected with a challenge.
	proof := nonceProof(t, key, "nonce-challenge", "", clk.Now(), "")
	tp, err := d.VerifyRequest(w, dpopRequest(t, "POST", fixtureHTU, proof), "")
	if err == nil {
		t.Fatalf("proof without a server nonce must be rejected, got thumbprint %q", tp)
	}
	if code := problemCode(t, err); code != httpx.CodeUnauthenticated {
		t.Fatalf("code = %s, want %s", code, httpx.CodeUnauthenticated)
	}
	if got := httpx.Status(problemCode(t, err)); got != http.StatusUnauthorized {
		t.Fatalf("nonce challenge must map to 401, got %d", got)
	}
	issued := w.Header().Get(NonceHeader)
	if issued == "" {
		t.Fatal("401 must carry a DPoP-Nonce header")
	}
	if issued != d.CurrentNonce() {
		t.Fatalf("DPoP-Nonce %q is not the current nonce %q", issued, d.CurrentNonce())
	}
	if wa := w.Header().Get("WWW-Authenticate"); !strings.Contains(wa, NonceError) {
		t.Fatalf("WWW-Authenticate %q must carry %s", wa, NonceError)
	}
	var p *httpx.Problem
	if !httpxAsProblem(err, &p) {
		t.Fatalf("challenge error %v is not a problem", err)
	}
	if sub, _ := p.Details["error"].(string); sub != NonceError {
		t.Fatalf("problem details error = %q, want %q", sub, NonceError)
	}
	if nonce, ok := NonceChallenge(err); !ok || nonce != issued {
		t.Fatalf("NonceChallenge(%v) = %q,%v, want %q,true", err, nonce, ok, issued)
	}

	// 2. Retry with the issued nonce: accepted, and it proves the key.
	tp, err = d.VerifyRequest(httptest.NewRecorder(), dpopRequest(t, "POST", fixtureHTU,
		nonceProof(t, key, "nonce-retry", issued, clk.Now(), "")), "")
	if err != nil {
		t.Fatalf("proof carrying the issued nonce must verify: %v", err)
	}
	want := thumbprintOf(t, key)
	if tp != want {
		t.Fatalf("thumbprint = %q, want %q", tp, want)
	}
}

// TestDPoPNonceMissingProofKeepsInvalidArgument: a request with no proof at all is a
// client error (400 INVALID_ARGUMENT), not a nonce challenge; only a well-formed proof
// that needs a nonce triggers the challenge.
func TestDPoPNonceMissingProofKeepsInvalidArgument(t *testing.T) {
	d, _, _ := newDPoPVerifier(t, true)
	w := httptest.NewRecorder()
	_, err := d.VerifyRequest(w, dpopRequest(t, "POST", fixtureHTU, ""), "")
	if code := problemCode(t, err); code != httpx.CodeInvalidArgument {
		t.Fatalf("code = %s, want %s", code, httpx.CodeInvalidArgument)
	}
	if w.Header().Get(NonceHeader) != "" {
		t.Fatal("no DPoP-Nonce header expected for a missing proof")
	}
}

// TestDPoPNonceRotation covers the 5 minute window: a proof signed with the nonce that
// was current when it was created stays valid through one rotation and dies in the
// next one, with a fresh nonce issued.
func TestDPoPNonceRotation(t *testing.T) {
	d, clk, key := newDPoPVerifier(t, true)
	start := nonceWindowOf(clk.Now())
	signed := d.CurrentNonce()

	// Cross into the next window: the proof's nonce is now the previous one.
	intoWindow(t, clk, start+1)
	if _, err := d.VerifyRequest(httptest.NewRecorder(),
		dpopRequest(t, "POST", fixtureHTU, nonceProof(t, key, "nonce-rot-1", signed, clk.Now(), "")), ""); err != nil {
		t.Fatalf("proof with the previous nonce must be accepted: %v", err)
	}

	// One window further it is stale: challenge with the new nonce.
	intoWindow(t, clk, start+2)
	w := httptest.NewRecorder()
	_, err := d.VerifyRequest(w, dpopRequest(t, "POST", fixtureHTU, nonceProof(t, key, "nonce-rot-2", signed, clk.Now(), "")), "")
	if err == nil {
		t.Fatal("proof with a two-window-old nonce must be rejected")
	}
	if code := problemCode(t, err); code != httpx.CodeUnauthenticated {
		t.Fatalf("code = %s, want %s", code, httpx.CodeUnauthenticated)
	}
	fresh := w.Header().Get(NonceHeader)
	if fresh == "" || fresh == signed || fresh != d.CurrentNonce() {
		t.Fatalf("stale nonce must yield the new current nonce, got %q (current %q, old %q)", fresh, d.CurrentNonce(), signed)
	}
	if _, err := d.VerifyRequest(httptest.NewRecorder(),
		dpopRequest(t, "POST", fixtureHTU, nonceProof(t, key, "nonce-rot-3", fresh, clk.Now(), "")), ""); err != nil {
		t.Fatalf("retry with the rotated nonce must verify: %v", err)
	}
}

// TestDPoPNonceOptionalStillRejectsStale: without RequireNonce a proof may omit the
// nonce, but a proof that carries one can never be replayed with a dead nonce.
func TestDPoPNonceOptionalStillRejectsStale(t *testing.T) {
	d, clk, key := newDPoPVerifier(t, false)
	start := nonceWindowOf(clk.Now())
	if _, err := d.VerifyRequest(httptest.NewRecorder(),
		dpopRequest(t, "POST", fixtureHTU, nonceProof(t, key, "nonce-optional", "", clk.Now(), "")), ""); err != nil {
		t.Fatalf("proof without a nonce must verify when nonces are optional: %v", err)
	}
	live := d.CurrentNonce()
	if _, err := d.VerifyRequest(httptest.NewRecorder(),
		dpopRequest(t, "POST", fixtureHTU, nonceProof(t, key, "nonce-optional-2", live, clk.Now(), "")), ""); err != nil {
		t.Fatalf("proof with the current nonce must verify: %v", err)
	}
	intoWindow(t, clk, start+2)
	w := httptest.NewRecorder()
	_, err := d.VerifyRequest(w, dpopRequest(t, "POST", fixtureHTU, nonceProof(t, key, "nonce-optional-3", live, clk.Now(), "")), "")
	if err == nil {
		t.Fatal("proof with a dead nonce must be rejected even when nonces are optional")
	}
	if code := problemCode(t, err); code != httpx.CodeUnauthenticated {
		t.Fatalf("code = %s, want %s", code, httpx.CodeUnauthenticated)
	}
	if w.Header().Get(NonceHeader) != d.CurrentNonce() {
		t.Fatalf("challenge must issue the current nonce")
	}
}

// TestDPoPNonceWithAccessToken binds the nonce to a proof that also carries ath, and
// TestDPoPChallenge checks the standalone challenge helper.
func TestDPoPNonceWithAccessToken(t *testing.T) {
	d, clk, key := newDPoPVerifier(t, true)
	nonce := d.CurrentNonce()
	proof := nonceProof(t, key, "nonce-ath", nonce, clk.Now(), athOf(fixtureToken))
	tp, err := d.VerifyRequest(httptest.NewRecorder(), dpopRequest(t, "POST", fixtureHTU, proof), fixtureToken)
	if err != nil {
		t.Fatalf("nonce+ath proof must verify: %v", err)
	}
	if tp != thumbprintOf(t, key) {
		t.Fatalf("unexpected thumbprint %q", tp)
	}
}

func TestDPoPChallenge(t *testing.T) {
	d, _, _ := newDPoPVerifier(t, true)
	w := httptest.NewRecorder()
	p := d.Challenge(w)
	if p.Code != httpx.CodeUnauthenticated {
		t.Fatalf("challenge code = %s, want %s", p.Code, httpx.CodeUnauthenticated)
	}
	if httpx.Status(p.Code) != http.StatusUnauthorized {
		t.Fatal("challenge must be a 401")
	}
	if w.Header().Get(NonceHeader) != d.CurrentNonce() {
		t.Fatalf("DPoP-Nonce = %q, want %q", w.Header().Get(NonceHeader), d.CurrentNonce())
	}
	if sub, _ := p.Details["error"].(string); sub != NonceError {
		t.Fatalf("details error = %q, want %q", sub, NonceError)
	}
}

func TestNonceChallengeHelpers(t *testing.T) {
	if nonce, ok := NonceChallenge(httpx.Errorf(httpx.CodeUnauthenticated, "nope")); ok || nonce != "" {
		t.Fatalf("NonceChallenge on an ordinary problem = %q,%v", nonce, ok)
	}
	if SetNonceHeader(httptest.NewRecorder(), httpx.Errorf(httpx.CodeInternal, "boom")) {
		t.Fatal("SetNonceHeader must not touch a non-challenge error")
	}
	if SetNonceHeader(nil, httpx.Errorf(httpx.CodeInternal, "boom")) {
		t.Fatal("SetNonceHeader must tolerate a nil writer")
	}
	// A challenge survives unwrapping and still yields its nonce.
	d, clk, key := newDPoPVerifier(t, true)
	err := func() error {
		_, err := d.VerifyRequest(httptest.NewRecorder(), dpopRequest(t, "POST", fixtureHTU,
			nonceProof(t, key, "nonce-wrap", "", clk.Now(), "")), "")
		return err
	}()
	if err == nil {
		t.Fatal("expected a nonce challenge")
	}
	nonce, ok := NonceChallenge(fmt.Errorf("while handling request: %w", err))
	if !ok || nonce == "" {
		t.Fatalf("NonceChallenge = %q,%v", nonce, ok)
	}
}

// TestDPoPNonceIsCaseSensitive guards the constant-time compare path against nonces
// that differ only in case or padding.
func TestDPoPNonceIsCaseSensitive(t *testing.T) {
	nm := NewNonceManager(fixtureNonceSecret())
	now := windowStart(5891076)
	live := nm.Current(now)
	if !nm.Accepts(live, now) {
		t.Fatal("exact nonce must be accepted")
	}
	if nm.Accepts(strings.ToUpper(live), now) {
		t.Fatal("upper-cased nonce must not be accepted")
	}
	if nm.Accepts(live+"A", now) {
		t.Fatal("extended nonce must not be accepted")
	}
}

// thumbprintOf is the RFC 7638 thumbprint a proof signed by key must yield.
func thumbprintOf(t *testing.T, key *ecdsa.PrivateKey) string {
	t.Helper()
	jwk := jwkMapOf(key)
	tp, err := ThumbprintEC(jwk["x"], jwk["y"])
	if err != nil {
		t.Fatal(err)
	}
	return tp
}

// intoWindow moves the clock just inside window n (one second after it opens).
func intoWindow(t *testing.T, clk *testutil.Clock, n int64) {
	t.Helper()
	target := windowStart(n).Add(time.Second)
	clk.Advance(target.Sub(clk.Now()))
	if got := nonceWindowOf(clk.Now()); got != n {
		t.Fatalf("clock is in window %d, want %d", got, n)
	}
}
