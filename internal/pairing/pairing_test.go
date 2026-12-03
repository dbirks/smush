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
	t.Helper()
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: key}, (&jose.SignerOptions{}).WithType("dpop+jwt").WithHeader("jwk", jose.JSONWebKey{Key: &key.PublicKey}))
	if err != nil {
		t.Fatal(err)
	}
	payload, _ := json.Marshal(map[string]any{"jti": jti, "htm": "POST", "htu": "https://example.test/api/v1/enrollments/poll", "iat": now.Unix()})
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
	wrong, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	_, err := poll(t, svc, clk, wrong, created.DeviceCode, "wrong")
	requireCode(t, err, httpx.CodeDenied)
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
