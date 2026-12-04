package releases

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"github.com/dbirks/smush/internal/testutil"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// fakeParitySeed is public test data, never a production signing key.
var fakeParitySeed = []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24, 25, 26, 27, 28, 29, 30, 31, 32}

func TestCounterParity(t *testing.T) {
	ctx := context.Background()
	bundle, err := os.ReadFile("../../protocol/fixtures/bundles/sdk-counter/bundle.js")
	if err != nil {
		t.Fatal(err)
	}
	priv := ed25519.NewKeyFromSeed(fakeParitySeed)
	pub := priv.Public().(ed25519.PublicKey)
	keyID := KeyID(pub)
	db := testutil.DB(t)
	keys := t.TempDir()
	if err := os.WriteFile(filepath.Join(keys, keyID+KeyFileSuffix), []byte(base64.StdEncoding.EncodeToString(priv)+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO signing_keys (key_id, public_key, private_ref, status, created_at, rotated_from) VALUES (?, ?, ?, 'active', '2026-12-03T00:00:00Z', NULL)`, keyID, base64.StdEncoding.EncodeToString(pub), keyID+KeyFileSuffix); err != nil {
		t.Fatal(err)
	}
	m := &Manifest{SchemaVersion: 1, AppID: "dev.smush.example.counter", AppUUID: "0a1b2c3d-0e0f-4114-8114-0d1e2f304152", DisplayName: "Counter", Generation: 1, RuntimeRange: ">=1.0.0 <2.0.0", SDKVersion: "1.0.0", UIProtocolVersion: 1, Targets: []string{"android", "ios", "preview", "watchos"}, EntryKind: "script", EntryObject: hashOf(bundle), EntryBytes: int64(len(bundle)), Assets: []Asset{}, RequestedCapabilities: []string{"storage.local"}, CreatedAt: "2026-12-03T00:00:00Z"}
	mustValid(t, m)
	canonical, err := canonicalValue(m)
	if err != nil {
		t.Fatal(err)
	}
	signer := NewSigner(db, keys, func() time.Time { return time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC) })
	sig, signedKey, err := signer.Sign(ctx, canonical)
	if err != nil {
		t.Fatal(err)
	}
	envelope := SignedRelease{Manifest: string(canonical), Signature: sig, KeyID: signedKey, Alg: Alg}
	if _, err := Verify(envelope, map[string]ed25519.PublicKey{keyID: pub}); err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{"bundle.js": bundle, "signed-release.json": mustMarshalIndent(envelope), "public-key.txt": []byte(base64.StdEncoding.EncodeToString(pub) + "\n")}
	dir := "../../fixtures/parity/counter"
	if os.Getenv("SMUSH_UPDATE_PARITY") != "" {
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
	}
	for name, want := range files {
		path := filepath.Join(dir, name)
		if os.Getenv("SMUSH_UPDATE_PARITY") != "" {
			if err := os.WriteFile(path, want, 0644); err != nil {
				t.Fatal(err)
			}
		}
		got, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s differs; run SMUSH_UPDATE_PARITY=1 go test -run TestCounterParity", path)
		}
	}
}

func TestAppleCounterParityFixtureCopy(t *testing.T) {
	source := "../../fixtures/parity/counter"
	target := "../../clients/apple/Packages/SmushCore/Tests/SmushCoreTests/Resources/parity/counter"
	entries, err := os.ReadDir(source)
	if err != nil {
		t.Fatal(err)
	}
	copies, err := os.ReadDir(target)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != len(copies) {
		t.Fatalf("fixture count differs: %d vs %d", len(entries), len(copies))
	}
	for i, entry := range entries {
		if entry.IsDir() || copies[i].IsDir() || entry.Name() != copies[i].Name() {
			t.Fatalf("fixture entry mismatch: %s", entry.Name())
		}
		a, err := os.ReadFile(filepath.Join(source, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(filepath.Join(target, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(a, b) {
			t.Errorf("Apple fixture differs: %s", entry.Name())
		}
	}
}
