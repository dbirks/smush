package releases

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/testutil"
)

func TestSignVerifyRoundTrip(t *testing.T) {
	ctx := context.Background()
	db := newDB(t)
	s := newSigner(t, db)
	keyID, pub, err := s.EnsureKey(ctx)
	if err != nil {
		t.Fatalf("EnsureKey: %v", err)
	}
	if keyID == "" || len(pub) != ed25519.PublicKeySize {
		t.Fatalf("keyID=%q pub=%d bytes", keyID, len(pub))
	}
	again, pub2, err := s.EnsureKey(ctx)
	if err != nil || again != keyID || !pub2.Equal(pub) {
		t.Fatalf("EnsureKey not idempotent: %q %v %v", again, pub2, err)
	}

	m := testManifest(testAppUUID(), 1)
	canonical := mustCanonical(t, m)
	sig, sigKeyID, err := s.Sign(ctx, canonical)
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	if sigKeyID != keyID {
		t.Errorf("Sign keyID = %q, want %q", sigKeyID, keyID)
	}
	if _, err := base64.StdEncoding.DecodeString(sig); err != nil {
		t.Errorf("signature is not std base64: %v", err)
	}
	mustVerify(t, SignedRelease{Manifest: string(canonical), Signature: sig, KeyID: sigKeyID, Alg: Alg},
		map[string]ed25519.PublicKey{keyID: pub})

	// Trust root exposes the active key, with a std-base64 public key.
	root, err := s.TrustRoot(ctx)
	if err != nil {
		t.Fatalf("TrustRoot: %v", err)
	}
	if len(root) != 1 || root[0].KeyID != keyID || root[0].Status != "active" {
		t.Fatalf("trust root = %+v", root)
	}
	if root[0].PublicKey != base64.StdEncoding.EncodeToString(pub) {
		t.Error("trust root public key encoding")
	}
}

func TestKeyFileModeAndFormat(t *testing.T) {
	ctx := context.Background()
	s := NewSigner(newDB(t), t.TempDir()+"/keys", testutil.NewClock().Now)
	keyID, pub, err := s.EnsureKey(ctx)
	if err != nil {
		t.Fatal(err)
	}
	path := s.keyPath(keyID)
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("key file: %v", err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("key file mode = %o, want 600", fi.Mode().Perm())
	}
	// The file holds base64 of the raw 64-byte private key plus a newline.
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(readFile(t, path))))
	if err != nil || len(raw) != ed25519.PrivateKeySize {
		t.Fatalf("key file content: len=%d err=%v", len(raw), err)
	}
	if !ed25519.NewKeyFromSeed(raw[:ed25519.SeedSize]).Public().(ed25519.PublicKey).Equal(pub) {
		t.Error("key file does not match reported public key")
	}
	// A group/world-readable key file is refused.
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Sign(ctx, []byte("x")); err == nil {
		t.Error("signing with a group-readable key file must fail")
	}
	// Missing key file is reported, not silently regenerated.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Sign(ctx, []byte("x")); err == nil {
		t.Error("missing key file must fail")
	}
}

func TestSignWithoutActiveKeyFails(t *testing.T) {
	_, _, err := newSigner(t, newDB(t)).Sign(context.Background(), []byte("x"))
	mustCode(t, err, httpx.CodeInternal)
}

func TestVerifyRejectsTampering(t *testing.T) {
	ctx := context.Background()
	db := newDB(t)
	s := newSigner(t, db)
	keyID, pub, err := s.EnsureKey(ctx)
	if err != nil {
		t.Fatal(err)
	}
	trusted := map[string]ed25519.PublicKey{keyID: pub}
	m := testManifest(testAppUUID(), 1)
	canonical := mustCanonical(t, m)
	sig, _, err := s.Sign(ctx, canonical)
	if err != nil {
		t.Fatal(err)
	}
	sr := SignedRelease{Manifest: string(canonical), Signature: sig, KeyID: keyID, Alg: Alg}

	cases := []struct {
		name    string
		mutate  func(*SignedRelease)
		wantTag string
	}{
		{"tampered manifest byte", func(bad *SignedRelease) { bad.Manifest = string(tamper(canonical)) }, httpx.CodeUnauthenticated},
		{"tampered signature", func(bad *SignedRelease) {
			raw, _ := base64.StdEncoding.DecodeString(bad.Signature)
			raw[0] ^= 0xff
			bad.Signature = base64.StdEncoding.EncodeToString(raw)
		}, httpx.CodeUnauthenticated},
		{"unknown key id", func(bad *SignedRelease) { bad.KeyID = "nope" }, httpx.CodeUnauthenticated},
		{"wrong alg", func(bad *SignedRelease) { bad.Alg = "HS256" }, httpx.CodeInvalidArgument},
		{"bad base64 signature", func(bad *SignedRelease) { bad.Signature = "!!" }, httpx.CodeInvalidArgument},
		{"empty manifest", func(bad *SignedRelease) { bad.Manifest = "" }, httpx.CodeInvalidArgument},
		{"signature over non-canonical text", func(bad *SignedRelease) {
			pretty, err := json.MarshalIndent(m, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			bad.Manifest = string(pretty)
		}, httpx.CodeUnauthenticated},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			bad := sr
			c.mutate(&bad)
			_, err := Verify(bad, trusted)
			mustCode(t, err, c.wantTag)
		})
	}
}

// TestVerifyRejectsUnknownField mirrors the device rule: the signature is checked
// over the exact bytes first, then the manifest is decoded strictly.
func TestVerifyRejectsUnknownField(t *testing.T) {
	ctx := context.Background()
	db := newDB(t)
	s := newSigner(t, db)
	keyID, pub, err := s.EnsureKey(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Sign arbitrary bytes so the payload carries a field manifest.v1 forbids.
	text := `{"schemaVersion":1,"appId":"com.example.release-test","appUuid":"` + testAppUUID() +
		`","generation":1,"runtimeRange":">=1.0.0 <2.0.0","sdkVersion":"1.0.0","uiProtocolVersion":1,` +
		`"targets":["watchos"],"entryKind":"script","entryObject":"` + fakeHash("e") + `","entryBytes":10,` +
		`"assets":[],"requestedCapabilities":[],"storageSchemaVersion":0,` +
		`"createdAt":"2026-12-03T00:00:00Z","evil":true}`
	sig, _, err := s.Sign(ctx, []byte(text))
	if err != nil {
		t.Fatal(err)
	}
	trusted := map[string]ed25519.PublicKey{keyID: pub}
	_, err = Verify(SignedRelease{Manifest: text, Signature: sig, KeyID: keyID, Alg: Alg}, trusted)
	mustCode(t, err, httpx.CodeInvalidArgument)
	if !strings.Contains(err.Error(), "evil") {
		t.Errorf("error should name the unknown field: %v", err)
	}
	// The signature covers the exact bytes, so re-indenting the payload fails.
	_, err = Verify(SignedRelease{Manifest: " " + text, Signature: sig, KeyID: keyID, Alg: Alg}, trusted)
	mustCode(t, err, httpx.CodeUnauthenticated)
	// A second JSON document after the manifest is rejected as trailing data.
	dup := string(mustCanonical(t, testManifest(testAppUUID(), 1)))
	dup += `{"schemaVersion":1}`
	dupSig, _, err := s.Sign(ctx, []byte(dup))
	if err != nil {
		t.Fatal(err)
	}
	_, err = Verify(SignedRelease{Manifest: dup, Signature: dupSig, KeyID: keyID, Alg: Alg}, trusted)
	mustCode(t, err, httpx.CodeInvalidArgument)
	if !strings.Contains(err.Error(), "trailing") {
		t.Errorf("message = %v", err)
	}
}

func TestRotateSignedByOldKey(t *testing.T) {
	ctx := context.Background()
	db := newDB(t)
	s := newSigner(t, db)
	oldID, oldPub, err := s.EnsureKey(ctx)
	if err != nil {
		t.Fatal(err)
	}
	m := testManifest(testAppUUID(), 1)
	canonical := mustCanonical(t, m)
	oldSig, _, err := s.Sign(ctx, canonical)
	if err != nil {
		t.Fatal(err)
	}

	statement, sig, err := s.Rotate(ctx)
	if err != nil {
		t.Fatalf("Rotate: %v", err)
	}
	var stmt struct {
		Type          string `json:"type"`
		NewKeyID      string `json:"newKeyId"`
		NewPublicKey  string `json:"newPublicKey"`
		PreviousKeyID string `json:"previousKeyId"`
		NotBefore     string `json:"notBefore"`
	}
	dec := json.NewDecoder(strings.NewReader(string(statement)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&stmt); err != nil {
		t.Fatalf("rotation statement: %v", err)
	}
	if stmt.Type != RotationType || stmt.PreviousKeyID != oldID {
		t.Errorf("statement = %+v", stmt)
	}
	if _, err := time.Parse(time.RFC3339, stmt.NotBefore); err != nil {
		t.Errorf("statement notBefore = %q", stmt.NotBefore)
	}
	raw, err := base64.StdEncoding.DecodeString(stmt.NewPublicKey)
	if err != nil {
		t.Fatal(err)
	}
	newPub := ed25519.PublicKey(raw)
	if stmt.NewKeyID != KeyID(newPub) {
		t.Errorf("newKeyId = %q, want %q", stmt.NewKeyID, KeyID(newPub))
	}
	// The statement verifies under the OLD key, over its exact bytes.
	sigs, err := base64.StdEncoding.DecodeString(sig)
	if err != nil {
		t.Fatal(err)
	}
	if !ed25519.Verify(oldPub, statement, sigs) {
		t.Fatal("rotation statement must verify with the old key")
	}
	// Statement bytes are canonical: re-canonicalising them is a no-op.
	again, err := canonicalValue(rawJSON{statement})
	if err != nil {
		t.Fatal(err)
	}
	if string(again) != string(statement) {
		t.Errorf("rotation statement is not canonical:\n%s\n%s", statement, again)
	}

	root := trustMap(t, s)
	if len(root) != 2 {
		t.Fatalf("trust root after rotation = %d keys, want 2", len(root))
	}
	statuses := map[string]string{}
	keys, err := s.TrustRoot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range keys {
		statuses[k.KeyID] = k.Status
	}
	if statuses[oldID] != "retired" || statuses[stmt.NewKeyID] != "active" {
		t.Errorf("statuses = %v", statuses)
	}
	// A release signed before rotation still verifies; new signatures use the new key.
	mustVerify(t, SignedRelease{Manifest: string(canonical), Signature: oldSig, KeyID: oldID, Alg: Alg}, root)
	newSig, newID, err := s.Sign(ctx, canonical)
	if err != nil {
		t.Fatal(err)
	}
	if newID != stmt.NewKeyID {
		t.Errorf("active key after rotation = %q, want %q", newID, stmt.NewKeyID)
	}
	mustVerify(t, SignedRelease{Manifest: string(canonical), Signature: newSig, KeyID: newID, Alg: Alg}, root)

	if _, _, err := s.Rotate(ctx); err != nil {
		t.Errorf("second Rotate: %v", err)
	}
	fresh := NewSigner(newDB(t), t.TempDir()+"/keys", testutil.NewClock().Now)
	_, _, err = fresh.Rotate(ctx)
	mustCode(t, err, httpx.CodeConflict)
}

func TestKeyIDDerivation(t *testing.T) {
	pub := ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize)).Public().(ed25519.PublicKey)
	got := KeyID(pub)
	// base64url without padding over 16 bytes is 22 characters.
	if len(got) != 22 || strings.ContainsAny(got, "+/=") {
		t.Errorf("KeyID = %q", got)
	}
	if got != KeyID(pub) {
		t.Error("KeyID not deterministic")
	}
}

// rawJSON re-emits stored JSON so canonicalValue can be applied to it again.
type rawJSON struct{ raw []byte }

func (j rawJSON) MarshalJSON() ([]byte, error) { return j.raw, nil }
