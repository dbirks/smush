package api

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
)

func TestDeviceEnrollmentAndSync(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	s, err := New(ctx, Options{Paths: testPaths(t), Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	boot, _, err := s.Bootstrap(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.auth.RedeemBootstrap(ctx, boot, "test"); err != nil {
		t.Fatal(err)
	}
	var adminID string
	if err = s.db.QueryRow(`SELECT id FROM administrators WHERE username='admin'`).Scan(&adminID); err != nil {
		t.Fatal(err)
	}
	admin, err := s.auth.CreateToken(ctx, adminID, "test", []string{"admin"}, nil, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	call := func(method, path string, body any, authorization, proof string) *httptest.ResponseRecorder {
		t.Helper()
		var b []byte
		if body != nil {
			b, _ = json.Marshal(body)
		}
		r := httptest.NewRequest(method, "http://example.test/api/v1"+path, bytes.NewReader(b))
		if authorization != "" {
			r.Header.Set("Authorization", authorization)
		}
		if proof != "" {
			r.Header.Set("DPoP", proof)
		}
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		return w
	}
	proof := func(method, path, jti, token string) string {
		t.Helper()
		signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: key}, (&jose.SignerOptions{}).WithType("dpop+jwt").WithHeader("jwk", jose.JSONWebKey{Key: &key.PublicKey}))
		if err != nil {
			t.Fatal(err)
		}
		claims := map[string]any{"jti": jti, "htm": method, "htu": "http://example.test/api/v1" + path, "iat": now.Unix()}
		if token != "" {
			h := sha256.Sum256([]byte(token))
			claims["ath"] = base64.RawURLEncoding.EncodeToString(h[:])
		}
		b, _ := json.Marshal(claims)
		sig, err := signer.Sign(b)
		if err != nil {
			t.Fatal(err)
		}
		out, err := sig.CompactSerialize()
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	w := call("POST", "/enrollments", map[string]any{"publicJwk": jose.JSONWebKey{Key: &key.PublicKey}, "label": "watch", "platform": "watchos", "runtimeVersion": "1", "nonce": "test"}, "", "")
	if w.Code != 201 {
		t.Fatalf("enroll: %d %s", w.Code, w.Body)
	}
	var e struct {
		DeviceCode string `json:"deviceCode"`
		UserPhrase string `json:"userPhrase"`
	}
	if err = json.Unmarshal(w.Body.Bytes(), &e); err != nil {
		t.Fatal(err)
	}
	w = call("POST", "/admin/enrollments/approve-phrase", map[string]any{"phrase": e.UserPhrase}, "Bearer "+admin, "")
	if w.Code != 200 {
		t.Fatalf("approve: %d %s", w.Code, w.Body)
	}
	w = call("POST", "/enrollments/poll", map[string]any{"deviceCode": e.DeviceCode}, "", proof("POST", "/enrollments/poll", "poll", ""))
	if w.Code != 200 {
		t.Fatalf("poll: %d %s", w.Code, w.Body)
	}
	var tokens struct {
		DeviceID    string `json:"deviceId"`
		AccessToken string `json:"accessToken"`
	}
	if err = json.Unmarshal(w.Body.Bytes(), &tokens); err != nil {
		t.Fatal(err)
	}
	p := proof("GET", "/device/sync", "sync", tokens.AccessToken)
	auth := "DPoP " + tokens.AccessToken
	w = call("GET", "/device/sync", nil, auth, p)
	if w.Code != 200 {
		t.Fatalf("sync: %d %s", w.Code, w.Body)
	}
	w = call("GET", "/device/sync", nil, auth, p)
	if w.Code != 401 {
		t.Fatalf("replay: %d %s", w.Code, w.Body)
	}
	w = call("POST", "/devices/"+tokens.DeviceID+"/revoke", map[string]bool{"confirm": true}, "Bearer "+admin, "")
	if w.Code != 200 {
		t.Fatalf("revoke: %d %s", w.Code, w.Body)
	}
	w = call("GET", "/device/sync", nil, auth, proof("GET", "/device/sync", "after-revoke", tokens.AccessToken))
	if w.Code != 401 {
		t.Fatalf("revoked: %d %s", w.Code, w.Body)
	}
}
