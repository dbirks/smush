package pairing

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/devices"
	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/testutil"
	"github.com/go-jose/go-jose/v4"
)

type testTrust struct{}

func (testTrust) TrustRoot(context.Context) (any, error) { return []string{"test-root"}, nil }

func testEnrollment(t *testing.T) (*Service, *devices.Service, *testutil.Clock, *ecdsa.PrivateKey, *CreateEnrollmentResponse) {
	t.Helper()
	db := testutil.DB(t)
	clk := testutil.NewClock()
	dev := devices.New(db, clk.Now)
	svc := New(db, dev, testTrust{}, clk.Now)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(jose.JSONWebKey{Key: &key.PublicKey})
	if err != nil {
		t.Fatal(err)
	}
	res, err := svc.CreateEnrollment(context.Background(), CreateEnrollmentRequest{PublicJWK: raw, Label: "watch", Platform: "watchos", RuntimeVersion: "1", Nonce: "test"}, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	return svc, dev, clk, key, res
}
func testProof(t *testing.T, key *ecdsa.PrivateKey, now time.Time, jti string) string {
	return testProofHTU(t, key, now, jti, "https://example.test/api/v1/enrollments/poll")
}
func testProofHTU(t *testing.T, key *ecdsa.PrivateKey, now time.Time, jti, htu string) string {
	t.Helper()
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: key}, (&jose.SignerOptions{}).WithType("dpop+jwt").WithHeader("jwk", jose.JSONWebKey{Key: &key.PublicKey}))
	if err != nil {
		t.Fatal(err)
	}
	payload, _ := json.Marshal(map[string]any{"jti": jti, "htm": "POST", "htu": htu, "iat": now.Unix()})
	signed, err := signer.Sign(payload)
	if err != nil {
		t.Fatal(err)
	}
	proof, err := signed.CompactSerialize()
	if err != nil {
		t.Fatal(err)
	}
	return proof
}
func poll(t *testing.T, svc *Service, clk *testutil.Clock, key *ecdsa.PrivateKey, code, jti string) (*PollOutcome, error) {
	t.Helper()
	return svc.Poll(context.Background(), code, testProof(t, key, clk.Now(), jti), "POST", "https://example.test/api/v1/enrollments/poll")
}
func requireCode(t *testing.T, err error, code string) {
	t.Helper()
	p, ok := err.(*httpx.Problem)
	if !ok || p.Code != code {
		t.Fatalf("got %v, want %s", err, code)
	}
}
func TestEnrollmentFlow(t *testing.T) {
	svc, dev, clk, key, created := testEnrollment(t)
	ctx := context.Background()
	var codeHash, phraseHash string
	if err := svc.db.QueryRow(`SELECT device_code_hash, phrase_hash FROM enrollments WHERE id=?`, created.EnrollmentID).Scan(&codeHash, &phraseHash); err != nil {
		t.Fatal(err)
	}
	if codeHash == created.DeviceCode || phraseHash == created.UserPhrase || phraseHash != PhraseHash(NormalizePhrase(created.UserPhrase)) {
		t.Fatal("credentials not hashed")
	}
	// M3-003: a proof signed by the wrong key gets the uniform public error,
	// identical to the unknown-code answer (INVALID_ARGUMENT, not DENIED).
	wrong, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	_, err := poll(t, svc, clk, wrong, created.DeviceCode, "wrong")
	requireCode(t, err, httpx.CodeInvalidArgument)
	p, err := poll(t, svc, clk, key, created.DeviceCode, "first")
	if err != nil || p.State != "authorization_pending" {
		t.Fatalf("pending: %v %v", p, err)
	}
	p, err = poll(t, svc, clk, key, created.DeviceCode, "second")
	if err != nil || p.State != "slow_down" {
		t.Fatalf("slow: %v %v", p, err)
	}
	if _, err := svc.ApprovePhrase(ctx, created.UserPhrase, "admin"); err != nil {
		t.Fatal(err)
	}
	clk.Advance(PollInterval)
	p, err = poll(t, svc, clk, key, created.DeviceCode, "third")
	if err != nil {
		t.Fatal(err)
	}
	if p.Tokens == nil || p.Tokens.AccessToken == "" || p.Tokens.TrustRoot == nil {
		t.Fatalf("bad result: %+v", p)
	}
	_, err = poll(t, svc, clk, key, created.DeviceCode, "fourth")
	requireCode(t, err, httpx.CodeInvalidArgument)
	if err := dev.Revoke(ctx, p.Device); err != nil {
		t.Fatal(err)
	}
	_, _, err = dev.RotateRefresh(ctx, "wrong", p.Tokens.RefreshToken)
	requireCode(t, err, httpx.CodeUnauthenticated)
}
func TestEnrollmentExpiryAndLimits(t *testing.T) {
	svc, _, clk, key, created := testEnrollment(t)
	clk.Advance(EnrollmentTTL)
	_, err := poll(t, svc, clk, key, created.DeviceCode, "expired")
	requireCode(t, err, httpx.CodeInvalidArgument)
	_, err = svc.ApprovePhrase(context.Background(), created.UserPhrase, "admin")
	requireCode(t, err, httpx.CodeNotFound)
	raw, _ := json.Marshal(jose.JSONWebKey{Key: &key.PublicKey})
	req := CreateEnrollmentRequest{PublicJWK: raw, Label: "watch", Platform: "watchos", RuntimeVersion: "1", Nonce: "test"}
	for i := 0; i < 4; i++ {
		if _, err := svc.CreateEnrollment(context.Background(), req, "127.0.0.1"); err != nil {
			t.Fatal(err)
		}
	}
	_, err = svc.CreateEnrollment(context.Background(), req, "127.0.0.1")
	requireCode(t, err, httpx.CodeQuota)
	for i := 0; i < 16; i++ {
		if _, err := svc.CreateEnrollment(context.Background(), req, fmt.Sprint(i)); err != nil {
			t.Fatal(err)
		}
	}
	_, err = svc.CreateEnrollment(context.Background(), req, "extra")
	requireCode(t, err, httpx.CodeQuota)
}
func TestPrivateJWKRejected(t *testing.T) {
	svc, _, _, key, _ := testEnrollment(t)
	raw, _ := json.Marshal(jose.JSONWebKey{Key: key})
	_, err := svc.CreateEnrollment(context.Background(), CreateEnrollmentRequest{PublicJWK: raw, Label: "x", Platform: "ios", RuntimeVersion: "1", Nonce: "x"}, "other")
	requireCode(t, err, httpx.CodeInvalidArgument)
}

func TestRevokedBeforeRedemption(t *testing.T) {
	svc, dev, clk, key, created := testEnrollment(t)
	ctx := context.Background()
	if _, err := svc.ApprovePhrase(ctx, created.UserPhrase, "admin"); err != nil {
		t.Fatal(err)
	}
	var deviceID string
	if err := svc.db.QueryRowContext(ctx, `SELECT device_id FROM enrollments WHERE id = ?`, created.EnrollmentID).Scan(&deviceID); err != nil {
		t.Fatal(err)
	}
	if err := dev.Revoke(ctx, deviceID); err != nil {
		t.Fatal(err)
	}
	_, err := poll(t, svc, clk, key, created.DeviceCode, "revoked")
	requireCode(t, err, httpx.CodeDenied)
}

// TestPollUniformError (M3-003): unknown device code, invalid proof and wrong-key
// proof all return the same public error (same code + message, so the rendered
// HTTP body is identical) after comparable processing.
func TestPollUniformError(t *testing.T) {
	svc, _, clk, key, created := testEnrollment(t)
	ctx := context.Background()
	htu := "https://example.test/api/v1/enrollments/poll"

	// unknown device code, with a valid proof signed by the enrollment key
	_, errUnknown := svc.Poll(ctx, "not-a-real-device-code", testProof(t, key, clk.Now(), "u-1"), "POST", htu)
	// known code, proof signed by the wrong key
	wrong, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	_, errWrongKey := svc.Poll(ctx, created.DeviceCode, testProof(t, wrong, clk.Now(), "u-2"), "POST", htu)
	// known code, proof for the wrong URL
	_, errWrongHTU := svc.Poll(ctx, created.DeviceCode,
		testProofHTU(t, key, clk.Now(), "u-3", "https://evil.test/api/v1/enrollments/poll"), "POST", htu)
	// known code, garbage proof
	_, errGarbage := svc.Poll(ctx, created.DeviceCode, "garbage", "POST", htu)

	for name, err := range map[string]error{
		"unknown code":  errUnknown,
		"wrong key":     errWrongKey,
		"wrong htu":     errWrongHTU,
		"garbage proof": errGarbage,
	} {
		p, ok := err.(*httpx.Problem)
		if !ok || p.Code != httpx.CodeInvalidArgument {
			t.Fatalf("%s: got %v, want INVALID_ARGUMENT problem", name, err)
		}
	}
	if errUnknown.Error() != errWrongKey.Error() ||
		errUnknown.Error() != errWrongHTU.Error() ||
		errUnknown.Error() != errGarbage.Error() {
		t.Fatalf("errors not uniform:\n%q\n%q\n%q\n%q", errUnknown, errWrongKey, errWrongHTU, errGarbage)
	}
}

// TestEnrollmentGlobalRateLimit (M3-002): the global sliding-window limit counts
// attempts (allowed or rejected) over the window, independent of the pending cap;
// it slides with the injected clock.
func TestEnrollmentGlobalRateLimit(t *testing.T) {
	db := testutil.DB(t)
	clk := testutil.NewClock()
	dev := devices.New(db, clk.Now)
	svc := New(db, dev, testTrust{}, clk.Now)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(jose.JSONWebKey{Key: &key.PublicKey})
	req := CreateEnrollmentRequest{PublicJWK: raw, Label: "watch", Platform: "watchos", RuntimeVersion: "1", Nonce: "test"}
	ctx := context.Background()
	ip := func(i int) string { return fmt.Sprintf("10.9.%d.%d", i/256, i%256) }

	// Small global window for the test: 4 attempts per rateWindow, all clients.
	svc.globalLimit = newSlidingLimiter(4, rateWindow, 64)

	// 4 attempts from 4 distinct IPs: within the global limit.
	for i := 0; i < 4; i++ {
		if _, err := svc.CreateEnrollment(ctx, req, ip(i)); err != nil {
			t.Fatalf("attempt %d: %v", i, err)
		}
	}
	// 5th from a fresh IP: the global limit is hit even though the per-IP and
	// pending caps have headroom.
	_, err = svc.CreateEnrollment(ctx, req, ip(90))
	requireCode(t, err, httpx.CodeQuota)
	// Rejected attempts are counted too: still over the limit.
	_, err = svc.CreateEnrollment(ctx, req, ip(91))
	requireCode(t, err, httpx.CodeQuota)
	// The window slides: after rateWindow the counter is empty again.
	clk.Advance(rateWindow + time.Second)
	if _, err := svc.CreateEnrollment(ctx, req, ip(92)); err != nil {
		t.Fatalf("after window: %v", err)
	}
}

// TestEnrollmentLimitsAcrossRestart (M3-002): the attempt limiters are in-memory
// and reset on restart; the DB-backed pending cap survives it.
func TestEnrollmentLimitsAcrossRestart(t *testing.T) {
	db := testutil.DB(t)
	clk := testutil.NewClock()
	dev := devices.New(db, clk.Now)
	svc := New(db, dev, testTrust{}, clk.Now)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(jose.JSONWebKey{Key: &key.PublicKey})
	req := CreateEnrollmentRequest{PublicJWK: raw, Label: "watch", Platform: "watchos", RuntimeVersion: "1", Nonce: "test"}
	ctx := context.Background()
	const ip = "10.10.10.10"

	// Fill the per-IP window.
	for i := 0; i < MaxEnrollmentsPerIP; i++ {
		if _, err := svc.CreateEnrollment(ctx, req, ip); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := svc.CreateEnrollment(ctx, req, ip); err == nil {
		t.Fatal("per-IP limit not enforced")
	}

	// Restart: same database, fresh in-memory limiters.
	svc2 := New(db, dev, testTrust{}, clk.Now)
	if _, err := svc2.CreateEnrollment(ctx, req, ip); err != nil {
		t.Fatalf("after restart the reset per-IP limiter should allow: %v", err)
	}
	// 5 + 1 = 6 pending so far; fill the pending cap from fresh IPs.
	for i := 0; i < MaxPendingEnrollments-6; i++ {
		ipAddr := fmt.Sprintf("10.20.%d.%d", i/256, i%256)
		if _, err := svc2.CreateEnrollment(ctx, req, ipAddr); err != nil {
			t.Fatalf("fill %d: %v", i, err)
		}
	}
	// Pending cap holds across the restart.
	_, err = svc2.CreateEnrollment(ctx, req, "10.20.255.255")
	requireCode(t, err, httpx.CodeQuota)
}

// TestSlidingLimiter unit-tests the bounded sliding-window limiter: window
// sliding, rejected attempts counted, and the bounded key map (M3-002).
func TestSlidingLimiter(t *testing.T) {
	clk := testutil.NewClock()

	t.Run("window slides", func(t *testing.T) {
		l := newSlidingLimiter(2, time.Minute, 8)
		t0 := clk.Now()
		if !l.Allow("a", t0) || !l.Allow("a", t0) || l.Allow("a", t0) {
			t.Fatal("limit 2 not enforced at t0")
		}
		clk.Advance(31 * time.Second)
		if l.Allow("a", clk.Now()) {
			t.Fatal("no slot freed yet within the window")
		}
		clk.Advance(time.Minute) // first two hits are out of the window
		if !l.Allow("a", clk.Now()) {
			t.Fatal("window should have fully slid")
		}
	})

	t.Run("rejected attempts are recorded", func(t *testing.T) {
		l := newSlidingLimiter(2, time.Minute, 8)
		t0 := clk.Now()
		if !l.Allow("x", t0) {
			t.Fatal("first should pass")
		}
		clk.Advance(10 * time.Second)
		if !l.Allow("x", clk.Now()) || l.Allow("x", clk.Now()) {
			t.Fatal("second passes, third within window rejected")
		}
		// The success at t0 has left the window, but the rejected attempt at
		// t0+10s stays: without counting rejections the limit would reopen.
		clk.Advance(41 * time.Second) // t0+51s
		if l.Allow("x", clk.Now()) {
			t.Fatal("rejected attempts must count against the window")
		}
	})

	t.Run("bounded memory", func(t *testing.T) {
		l := newSlidingLimiter(2, time.Minute, 3)
		t0 := clk.Now()
		for _, k := range []string{"a", "b", "c"} {
			l.Allow(k, t0)
		}
		clk.Advance(time.Minute + time.Second) // a,b,c expire
		t1 := clk.Now()
		l.Allow("d", t1) // new key at the cap: expired keys are swept first
		l.Allow("e", t1)
		l.Allow("f", t1)
		l.Allow("g", t1) // at the cap with live entries: oldest evicted
		if len(l.hits) > 3 {
			t.Fatalf("map not bounded: %d keys", len(l.hits))
		}
		// The limit is still enforced for a tracked key.
		if !l.Allow("g", t1) {
			t.Fatal("g should have a free slot")
		}
		if l.Allow("g", t1) {
			t.Fatal("g should be at the limit")
		}
	})
}
