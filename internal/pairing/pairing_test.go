package pairing

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"fmt"
	"sync"
	"sync/atomic"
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

	verifications := 0
	verify := svc.verifyProof
	svc.verifyProof = func(ctx context.Context, db *sql.DB, now time.Time, proof, method, htu, token string) (string, error) {
		verifications++
		return verify(ctx, db, now, proof, method, htu, token)
	}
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

	if verifications != 4 {
		t.Fatalf("got %d proof verifications, want 4", verifications)
	}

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
	svc.globalLimit = 4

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
	// The window slides: after rateWindow + rateBucketSize the conservative
	// bucket has fully exited the window.
	clk.Advance(rateWindow + rateBucketSize)
	if _, err := svc.CreateEnrollment(ctx, req, ip(92)); err != nil {
		t.Fatalf("after window: %v", err)
	}
}

// TestEnrollmentLimitsAcrossRestart checks the process-local per-IP limit and persistent pending cap.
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

func TestGlobalEnrollmentLimitAcrossRestart(t *testing.T) {
	db := testutil.DB(t)
	clk := testutil.NewClock()
	svc := New(db, devices.New(db, clk.Now), testTrust{}, clk.Now)
	svc.globalLimit = 4
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(jose.JSONWebKey{Key: &key.PublicKey})
	req := CreateEnrollmentRequest{PublicJWK: raw, Label: "watch", Platform: "watchos", RuntimeVersion: "1", Nonce: "test"}
	ctx := context.Background()
	for i := 0; i < 4; i++ {
		if _, err := svc.CreateEnrollment(ctx, req, fmt.Sprintf("client-%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	svc = New(db, devices.New(db, clk.Now), testTrust{}, clk.Now)
	svc.globalLimit = 4
	_, err = svc.CreateEnrollment(ctx, req, "new-client")
	requireCode(t, err, httpx.CodeQuota)
	clk.Advance(rateWindow + rateBucketSize)
	if _, err := svc.CreateEnrollment(ctx, req, "new-client"); err != nil {
		t.Fatalf("after window: %v", err)
	}
	if _, err := Purge(ctx, db, clk.Now()); err != nil {
		t.Fatal(err)
	}
	var rows int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM pairing_attempts`).Scan(&rows); err != nil || rows != 1 {
		t.Fatalf("attempt rows after purge: %d, %v", rows, err)
	}
}

// TestGlobalEnrollmentFloodBounded verifies RR14-001 / M3-002:
// (a) a 10,000-request over-limit flood keeps counter rows bounded by rateBucketCount+1
//
//	and rejects every request after the 50-attempt limit without writing;
//
// (b) restarting (new Service on the same DB) preserves the persisted bucket count;
// (c) once the conservative window passes, old buckets are purged and enrollment is allowed again.
func TestGlobalEnrollmentFloodBounded(t *testing.T) {
	db := testutil.DB(t)
	clk := testutil.NewClock()
	svc := New(db, devices.New(db, clk.Now), testTrust{}, clk.Now)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(jose.JSONWebKey{Key: &key.PublicKey})
	req := CreateEnrollmentRequest{PublicJWK: raw, Label: "watch", Platform: "watchos", RuntimeVersion: "1", Nonce: "test"}
	ctx := context.Background()

	// Fill the 50-attempt global limit evenly across all 10 one-minute buckets
	// in rateWindow, denying each created enrollment so the pending cap (20)
	// does not mask the global limit.
	for b := 0; b < int(rateBucketCount); b++ {
		if b > 0 {
			clk.Advance(rateBucketSize)
		}
		for j := 0; j < MaxGlobalEnrollmentsPerWindow/int(rateBucketCount); j++ {
			ip := fmt.Sprintf("10.50.%d.%d", b, j)
			res, err := svc.CreateEnrollment(ctx, req, ip)
			if err != nil {
				t.Fatalf("seed bucket %d.%d: %v", b, j, err)
			}
			if _, err := svc.Deny(ctx, res.EnrollmentID, "admin"); err != nil {
				t.Fatalf("deny seed %d.%d: %v", b, j, err)
			}
		}
	}

	// (a) Flood 10,000 over-limit enrollment attempts from distinct IPs.
	const floodCount = 10000
	for i := 0; i < floodCount; i++ {
		ip := fmt.Sprintf("198.51.%d.%d", (i>>8)&0xff, i&0xff)
		_, err := svc.CreateEnrollment(ctx, req, ip)
		requireCode(t, err, httpx.CodeQuota)
	}

	var rows, total int64
	if err := db.QueryRowContext(ctx, `SELECT count(*), COALESCE(SUM(attempts), 0) FROM pairing_attempts`).Scan(&rows, &total); err != nil {
		t.Fatal(err)
	}
	if rows > rateBucketCount+1 {
		t.Fatalf("pairing_attempts row count = %d, want <= %d", rows, rateBucketCount+1)
	}
	if total != MaxGlobalEnrollmentsPerWindow {
		t.Fatalf("pairing_attempts sum = %d after flood, want %d (no writes once over limit)", total, MaxGlobalEnrollmentsPerWindow)
	}

	// (b) Restart: a new Service on the same DB preserves the global count.
	svc = New(db, devices.New(db, clk.Now), testTrust{}, clk.Now)
	_, err = svc.CreateEnrollment(ctx, req, "203.0.113.1")
	requireCode(t, err, httpx.CodeQuota)

	// (c) After the conservative window passes, old buckets are purged and enrollment works again.
	clk.Advance(rateWindow + rateBucketSize)
	if _, err := Purge(ctx, db, clk.Now()); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM pairing_attempts`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 0 {
		t.Fatalf("pairing_attempts rows after window purge = %d, want 0", rows)
	}
	if _, err := svc.CreateEnrollment(ctx, req, "203.0.113.2"); err != nil {
		t.Fatalf("enrollment after window expired: %v", err)
	}
	if err := db.QueryRowContext(ctx, `SELECT count(*), COALESCE(SUM(attempts), 0) FROM pairing_attempts`).Scan(&rows, &total); err != nil {
		t.Fatal(err)
	}
	if rows != 1 || total != 1 {
		t.Fatalf("post-window rows=%d sum=%d, want 1 and 1", rows, total)
	}
}

// TestGlobalEnrollmentConcurrentClients verifies RR14-001 (d): concurrent clients
// running in parallel cannot race past the global limit.
func TestGlobalEnrollmentConcurrentClients(t *testing.T) {
	t.Parallel()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(jose.JSONWebKey{Key: &key.PublicKey})
	req := CreateEnrollmentRequest{PublicJWK: raw, Label: "watch", Platform: "watchos", RuntimeVersion: "1", Nonce: "test"}

	// Use a limit below MaxPendingEnrollments so every rejection comes from
	// the global rate limiter rather than the pending cap.
	const limit = 15
	const clients = 48

	t.Run("shared service", func(t *testing.T) {
		t.Parallel()
		db := testutil.DB(t)
		clk := testutil.NewClock()
		svc := New(db, devices.New(db, clk.Now), testTrust{}, clk.Now)
		svc.globalLimit = limit

		runConcurrentEnrollments(t, db, clients, limit, func(i int) error {
			_, err := svc.CreateEnrollment(context.Background(), req, fmt.Sprintf("10.60.%d.%d", i/256, i%256))
			return err
		})
	})

	t.Run("multiple services on same db", func(t *testing.T) {
		t.Parallel()
		db := testutil.DB(t)
		clk := testutil.NewClock()

		runConcurrentEnrollments(t, db, clients, limit, func(i int) error {
			svc := New(db, devices.New(db, clk.Now), testTrust{}, clk.Now)
			svc.globalLimit = limit
			_, err := svc.CreateEnrollment(context.Background(), req, fmt.Sprintf("10.61.%d.%d", i/256, i%256))
			return err
		})
	})
}

func runConcurrentEnrollments(t *testing.T, db *sql.DB, clients, limit int, fn func(i int) error) {
	t.Helper()
	var succeeded, quotaRejected atomic.Int64
	errs := make(chan error, clients)
	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(clients)
	for i := 0; i < clients; i++ {
		go func(idx int) {
			defer wg.Done()
			<-start
			err := fn(idx)
			if err == nil {
				succeeded.Add(1)
				return
			}
			p, ok := err.(*httpx.Problem)
			if ok && p.Code == httpx.CodeQuota {
				quotaRejected.Add(1)
				return
			}
			errs <- err
		}(i)
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("unexpected error from concurrent CreateEnrollment: %v", err)
	}
	if got := succeeded.Load(); got != int64(limit) {
		t.Fatalf("succeeded = %d, want %d", got, limit)
	}
	if got := quotaRejected.Load(); got != int64(clients-limit) {
		t.Fatalf("quotaRejected = %d, want %d", got, clients-limit)
	}
	var rows, total int64
	if err := db.QueryRow(`SELECT count(*), COALESCE(SUM(attempts), 0) FROM pairing_attempts`).Scan(&rows, &total); err != nil {
		t.Fatal(err)
	}
	if rows > rateBucketCount+1 {
		t.Fatalf("pairing_attempts rows = %d, want <= %d", rows, rateBucketCount+1)
	}
	if total != int64(limit) {
		t.Fatalf("pairing_attempts sum = %d, want %d", total, limit)
	}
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
		if l.KeyCount() > 3 {
			t.Fatalf("map not bounded: %d keys", l.KeyCount())
		}
		// The limit is still enforced for a tracked key.
		if !l.Allow("g", t1) {
			t.Fatal("g should have a free slot")
		}
		if l.Allow("g", t1) {
			t.Fatal("g should be at the limit")
		}
	})

	t.Run("rejected flood bounded per key", func(t *testing.T) {
		l := newSlidingLimiter(MaxEnrollmentsPerIP, rateWindow, 8)
		t0 := clk.Now()
		for i := 0; i < MaxEnrollmentsPerIP; i++ {
			if !l.Allow("flood-ip", t0) {
				t.Fatalf("seed hit %d should pass", i)
			}
		}
		for i := 0; i < 100000; i++ {
			if l.Allow("flood-ip", t0) {
				t.Fatalf("rejected flood hit %d unexpectedly passed", i)
			}
		}
		if got := l.EntryCount("flood-ip"); got > MaxEnrollmentsPerIP {
			t.Fatalf("stored hits = %d, want <= %d", got, MaxEnrollmentsPerIP)
		}
		// Allowed again once the window slides past the last hit.
		if !l.Allow("flood-ip", t0.Add(rateWindow+time.Second)) {
			t.Fatal("IP should be allowed again after window")
		}
	})
}

// TestPerIPFloodBounded verifies RR15-001 end-to-end on Service.CreateEnrollment:
// 100,000 rejected hits from one IP keep its per-IP slice bounded to
// MaxEnrollmentsPerIP, do not touch the global bucket table, and allow the IP
// again once the window passes.
func TestPerIPFloodBounded(t *testing.T) {
	db := testutil.DB(t)
	clk := testutil.NewClock()
	svc := New(db, devices.New(db, clk.Now), testTrust{}, clk.Now)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(jose.JSONWebKey{Key: &key.PublicKey})
	req := CreateEnrollmentRequest{PublicJWK: raw, Label: "watch", Platform: "watchos", RuntimeVersion: "1", Nonce: "test"}
	ctx := context.Background()

	const floodIP = "198.51.100.7"
	for i := 0; i < MaxEnrollmentsPerIP; i++ {
		if _, err := svc.CreateEnrollment(ctx, req, floodIP); err != nil {
			t.Fatalf("seed %d: %v", i, err)
		}
	}
	for i := 0; i < 100000; i++ {
		_, err := svc.CreateEnrollment(ctx, req, floodIP)
		requireCode(t, err, httpx.CodeQuota)
	}
	if got := svc.perIPLimit.EntryCount(floodIP); got > MaxEnrollmentsPerIP {
		t.Fatalf("per-IP stored entries = %d, want <= %d", got, MaxEnrollmentsPerIP)
	}
	var total int64
	if err := db.QueryRowContext(ctx, `SELECT COALESCE(SUM(attempts), 0) FROM pairing_attempts`).Scan(&total); err != nil {
		t.Fatal(err)
	}
	if total != MaxEnrollmentsPerIP {
		t.Fatalf("global pairing_attempts sum = %d, want %d (per-IP rejections must not exhaust global limit)", total, MaxEnrollmentsPerIP)
	}
	// Another IP still succeeds because global count stayed at 5.
	if _, err := svc.CreateEnrollment(ctx, req, "198.51.100.8"); err != nil {
		t.Fatalf("other IP blocked: %v", err)
	}
	// Flooded IP is allowed again once the window elapses.
	clk.Advance(rateWindow + time.Second)
	if _, err := svc.CreateEnrollment(ctx, req, floodIP); err != nil {
		t.Fatalf("flooded IP after window: %v", err)
	}
}

// TestSetPerIPLimit verifies the embedder/test override (testserver 429 fix):
// 0 keeps the default MaxEnrollmentsPerIP, and a larger value raises the limit.
func TestSetPerIPLimit(t *testing.T) {
	db := testutil.DB(t)
	clk := testutil.NewClock()
	svc := New(db, devices.New(db, clk.Now), testTrust{}, clk.Now)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(jose.JSONWebKey{Key: &key.PublicKey})
	req := CreateEnrollmentRequest{PublicJWK: raw, Label: "watch", Platform: "watchos", RuntimeVersion: "1", Nonce: "test"}
	ctx := context.Background()

	// 0 keeps the default: exactly MaxEnrollmentsPerIP from one IP pass, the next
	// is rejected with QUOTA.
	svc.SetPerIPLimit(0)
	for i := 0; i < MaxEnrollmentsPerIP; i++ {
		if _, err := svc.CreateEnrollment(ctx, req, "198.51.100.11"); err != nil {
			t.Fatalf("default seed %d: %v", i, err)
		}
	}
	_, err = svc.CreateEnrollment(ctx, req, "198.51.100.11")
	requireCode(t, err, httpx.CodeQuota)

	// A larger value raises the limit (fresh process-local limiter, fresh IP).
	raised := MaxEnrollmentsPerIP + 3
	svc.SetPerIPLimit(raised)
	for i := 0; i < raised; i++ {
		if _, err := svc.CreateEnrollment(ctx, req, "198.51.100.12"); err != nil {
			t.Fatalf("raised seed %d: %v", i, err)
		}
	}
	_, err = svc.CreateEnrollment(ctx, req, "198.51.100.12")
	requireCode(t, err, httpx.CodeQuota)
}

// TestGlobalEnrollmentConservativeBoundary verifies RR15-002: the boundary bucket
// overlapping the 10-minute window is included so attempts never expire early
// (50 attempts at 12:00:59 reject 50 attempts at 12:10:00, across restarts and
// Purge, until 12:11:00).
func TestGlobalEnrollmentConservativeBoundary(t *testing.T) {
	db := testutil.DB(t)
	start := time.Date(2026, 1, 2, 12, 0, 59, 0, time.UTC)
	clk := &testutil.Clock{T: start}
	svc := New(db, devices.New(db, clk.Now), testTrust{}, clk.Now)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(jose.JSONWebKey{Key: &key.PublicKey})
	req := CreateEnrollmentRequest{PublicJWK: raw, Label: "watch", Platform: "watchos", RuntimeVersion: "1", Nonce: "test"}
	ctx := context.Background()

	// 50 attempts at 12:00:59 (denying each so the pending cap is never hit).
	for i := 0; i < MaxGlobalEnrollmentsPerWindow; i++ {
		res, err := svc.CreateEnrollment(ctx, req, fmt.Sprintf("10.70.0.%d", i))
		if err != nil {
			t.Fatalf("batch 1 attempt %d: %v", i, err)
		}
		if _, err := svc.Deny(ctx, res.EnrollmentID, "admin"); err != nil {
			t.Fatalf("deny %d: %v", i, err)
		}
	}

	// At 12:10:00 (9m01s later), the 12:00 bucket overlaps the 10m window, so
	// a second batch of 50 attempts is rejected, even across a restart.
	clk.T = time.Date(2026, 1, 2, 12, 10, 0, 0, time.UTC)
	svc = New(db, devices.New(db, clk.Now), testTrust{}, clk.Now)
	for i := 0; i < MaxGlobalEnrollmentsPerWindow; i++ {
		_, err := svc.CreateEnrollment(ctx, req, fmt.Sprintf("10.71.0.%d", i))
		requireCode(t, err, httpx.CodeQuota)
	}

	// At 12:10:59, Purge still retains the overlapping 12:00 bucket and
	// enrollment remains rejected.
	clk.T = time.Date(2026, 1, 2, 12, 10, 59, 0, time.UTC)
	if _, err := Purge(ctx, db, clk.Now()); err != nil {
		t.Fatal(err)
	}
	_, err = svc.CreateEnrollment(ctx, req, "10.72.0.1")
	requireCode(t, err, httpx.CodeQuota)

	// At 12:11:00, the 12:00 bucket no longer overlaps the 10m window: Purge
	// removes it and new enrollment succeeds.
	clk.T = time.Date(2026, 1, 2, 12, 11, 0, 0, time.UTC)
	if _, err := Purge(ctx, db, clk.Now()); err != nil {
		t.Fatal(err)
	}
	var rows int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM pairing_attempts`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("pairing_attempts rows after 12:11:00 purge = %d, err=%v, want 0", rows, err)
	}
	if _, err := svc.CreateEnrollment(ctx, req, "10.72.0.2"); err != nil {
		t.Fatalf("after boundary bucket cleared: %v", err)
	}
}

func TestAttemptBucket(t *testing.T) {
	cases := []struct {
		t    time.Time
		want int64
	}{
		{time.Unix(0, -60_000_000_001), -2},
		{time.Unix(0, -60_000_000_000), -1},
		{time.Unix(0, -1), -1},
		{time.Unix(0, 0), 0},
		{time.Unix(0, 59_900_000_000), 0},
		{time.Unix(0, 60_000_000_000), 1},
	}
	for _, tc := range cases {
		if got := attemptBucket(tc.t); got != tc.want {
			t.Errorf("attemptBucket(%v) = %d, want %d", tc.t.UTC(), got, tc.want)
		}
	}
}

// insertEnrollment plants one synthetic enrollments row with an explicit state
// and expiry, so retention can be tested without driving the whole state machine.
func insertEnrollment(t *testing.T, db *sql.DB, id, state string, expiresAt time.Time) {
	t.Helper()
	_, err := db.Exec(
		`INSERT INTO enrollments (id, device_code_hash, phrase_hash, public_jwk, jwk_thumbprint, label, platform,
		                           runtime_version, client_ip, state, created_at, expires_at)
		 VALUES (?, ?, ?, '{}', ?, 'watch', 'watchos', '1', '127.0.0.1', ?, ?, ?)`,
		id, "code-"+id, "phrase-"+id, "thumb-"+id, state,
		expiresAt.Add(-EnrollmentTTL).UTC().Format(testTimeLayout), expiresAt.UTC().Format(testTimeLayout))
	if err != nil {
		t.Fatal(err)
	}
}

const testTimeLayout = "2006-01-02T15:04:05Z"

func enrollmentIDs(t *testing.T, db *sql.DB) map[string]bool {
	t.Helper()
	rows, err := db.Query(`SELECT id FROM enrollments`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		out[id] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// TestEnrollmentRetention (RR8-002): finished rows are deleted once they are
// EnrollmentRetention past expiry; live pending rows and everything inside the
// retention window survive.
func TestEnrollmentRetention(t *testing.T) {
	svc, _, clk, _, _ := testEnrollment(t)
	db := svc.db
	ctx := context.Background()
	now := clk.Now()

	insertEnrollment(t, db, "pending-live", StatePending, now.Add(time.Minute))
	insertEnrollment(t, db, "pending-old", StatePending, now.Add(-EnrollmentRetention-time.Hour))
	insertEnrollment(t, db, "approved-old", StateApproved, now.Add(-EnrollmentRetention-time.Hour))
	insertEnrollment(t, db, "denied-old", StateDenied, now.Add(-EnrollmentRetention-time.Hour))
	insertEnrollment(t, db, "expired-old", StateExpired, now.Add(-EnrollmentRetention-time.Hour))
	insertEnrollment(t, db, "redeemed-old", StateRedeemed, now.Add(-EnrollmentRetention-time.Hour))
	insertEnrollment(t, db, "denied-recent", StateDenied, now.Add(-time.Hour))
	insertEnrollment(t, db, "expired-recent", StateExpired, now.Add(-EnrollmentRetention+time.Minute))

	n, err := Purge(ctx, db, now)
	if err != nil {
		t.Fatal(err)
	}
	if n != 5 {
		t.Fatalf("purged %d rows, want 5", n)
	}
	got := enrollmentIDs(t, db)
	for _, id := range []string{"pending-live", "denied-recent", "expired-recent"} {
		if !got[id] {
			t.Fatalf("%s must survive the purge", id)
		}
	}
	for _, id := range []string{"pending-old", "approved-old", "denied-old", "expired-old", "redeemed-old"} {
		if got[id] {
			t.Fatalf("%s must be purged", id)
		}
	}

	// Idempotent: a second sweep removes nothing.
	if n, err := Purge(ctx, db, now); err != nil || n != 0 {
		t.Fatalf("second purge: %d rows, err %v", n, err)
	}

	// The clock moves: rows that were inside the window go when they are out of
	// it, and the live pending row still stays.
	clk.Advance(EnrollmentRetention)
	if n, err := Purge(ctx, db, clk.Now()); err != nil || n != 2 {
		t.Fatalf("after a retention period: %d rows, err %v, want 2 (denied-recent, expired-recent)", n, err)
	}
	if got := enrollmentIDs(t, db); !got["pending-live"] {
		t.Fatal("the live pending row must never be purged")
	}
}

// TestEnrollmentRetentionLazy: the enrollment path itself sweeps, so a server
// that never gets an admin action still bounds the table; the sweep is throttled
// per process by lazyPurgeInterval.
func TestEnrollmentRetentionLazy(t *testing.T) {
	svc, _, clk, key, _ := testEnrollment(t)
	db := svc.db
	ctx := context.Background()
	raw, _ := json.Marshal(jose.JSONWebKey{Key: &key.PublicKey})
	req := CreateEnrollmentRequest{PublicJWK: raw, Label: "watch", Platform: "watchos", RuntimeVersion: "1", Nonce: "lazy"}

	// testEnrollment already created one enrollment, so the throttle is armed at
	// the clock's start; move past it to see the sweep run.
	clk.Advance(lazyPurgeInterval + time.Second)
	insertEnrollment(t, db, "denied-old", StateDenied, clk.Now().Add(-EnrollmentRetention-time.Hour))
	if _, err := svc.CreateEnrollment(ctx, req, "10.1.1.1"); err != nil {
		t.Fatal(err)
	}
	if got := enrollmentIDs(t, db); got["denied-old"] {
		t.Fatal("CreateEnrollment must sweep the stale row")
	}
	if svc.lastPurge.IsZero() {
		t.Fatal("the lazy sweep must record when it ran")
	}

	// Throttled: inside lazyPurgeInterval the next create does not sweep again.
	insertEnrollment(t, db, "expired-old", StateExpired, clk.Now().Add(-EnrollmentRetention-time.Hour))
	if _, err := svc.CreateEnrollment(ctx, req, "10.1.1.2"); err != nil {
		t.Fatal(err)
	}
	if got := enrollmentIDs(t, db); !got["expired-old"] {
		t.Fatal("the sweep must be throttled within lazyPurgeInterval")
	}

	// After the throttle window the next create sweeps again.
	clk.Advance(lazyPurgeInterval + time.Second)
	if _, err := svc.CreateEnrollment(ctx, req, "10.1.1.3"); err != nil {
		t.Fatal(err)
	}
	if got := enrollmentIDs(t, db); got["expired-old"] {
		t.Fatal("stale row must be gone once the throttle window passes")
	}

	// PurgeOld is the same sweep through the service clock, for periodic wiring.
	insertEnrollment(t, db, "redeemed-old", StateRedeemed, clk.Now().Add(-EnrollmentRetention-time.Hour))
	if err := svc.PurgeOld(ctx); err != nil {
		t.Fatal(err)
	}
	if got := enrollmentIDs(t, db); got["redeemed-old"] {
		t.Fatal("PurgeOld must delete stale finished rows")
	}
}
