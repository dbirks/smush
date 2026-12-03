package releases

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/dbirks/smush/internal/testutil"
)

// hashBytes is sha256 over b.
func hashBytes(b []byte) []byte { s := sha256.Sum256(b); return s[:] }

// newDB returns a fresh control DB with all migrations applied.
func newDB(t *testing.T) *sql.DB {
	t.Helper()
	return testutil.DB(t)
}

// fakeHash returns an obviously synthetic content hash for label, so no fixture
// hash looks like a real artifact digest.
func fakeHash(label string) string { return hashOf([]byte("smush-test-object:" + label)) }

// appUUIDs are fixed synthetic UUIDv4 strings used by the tests.
var appUUIDs = []string{
	"0a1b2c3d-0e0f-4111-8111-0d1e2f304152",
	"0a1b2c3d-0e0f-4112-8112-0d1e2f304152",
	"0a1b2c3d-0e0f-4113-8113-0d1e2f304152",
}

// testAppUUID returns the fixture app UUID.
func testAppUUID() string { return appUUIDs[0] }

// insertApp adds the apps row that generations.app_id points at. Tests write it
// with SQL directly because internal/registry is another workstream's package.
func insertApp(t *testing.T, db *sql.DB, appUUID, appKey string) {
	t.Helper()
	const now = "2026-01-02T03:04:05Z"
	_, err := db.ExecContext(context.Background(),
		`INSERT INTO apps (id, app_key, slug, display_name, status, created_at, updated_at)
		 VALUES (?, ?, ?, ?, 'active', ?, ?)`,
		appUUID, appKey, strings.ReplaceAll(appKey, ".", "-"), "Test App", now, now)
	if err != nil {
		t.Fatalf("insert app: %v", err)
	}
}

// testManifest returns a valid manifest for appUUID at generation gen, with two
// assets and one target listed in non-canonical order.
func testManifest(appUUID string, gen int64) *Manifest {
	return &Manifest{
		SchemaVersion:     SchemaVersion,
		AppID:             "com.example.release-test",
		AppUUID:           appUUID,
		DisplayName:       "Release Test",
		Generation:        gen,
		ParentGeneration:  int64Ptr(gen - 1),
		RuntimeRange:      ">=1.0.0 <2.0.0",
		SDKVersion:        "1.0.0",
		UIProtocolVersion: UIProtocolVersion,
		Targets:           []string{"watchos", "ios", "preview"},
		EntryKind:         "react",
		EntryObject:       fakeHash("entry.js"),
		EntryBytes:        4096,
		Assets: []Asset{
			{Path: "icon.png", Hash: fakeHash("icon.png"), Bytes: 2048},
			{Path: "data/notes.json", Hash: fakeHash("notes.json"), Bytes: 512},
		},
		RequestedCapabilities: []string{"storage.local", "voice.dictate"},
		StorageSchemaVersion:  1,
		CreatedAt:             "2026-12-03T00:00:00Z",
	}
}

func int64Ptr(v int64) *int64 {
	if v < 1 {
		return nil
	}
	return &v
}

func mustValid(t *testing.T, m *Manifest) {
	t.Helper()
	if err := ValidateManifest(m); err != nil {
		t.Fatalf("ValidateManifest: %v", err)
	}
}

func mustCanonical(t *testing.T, m *Manifest) []byte {
	t.Helper()
	b, err := Canonical(m)
	if err != nil {
		t.Fatalf("Canonical: %v", err)
	}
	return b
}

func mustVerify(t *testing.T, sr SignedRelease, trusted map[string]ed25519.PublicKey) *Manifest {
	t.Helper()
	m, err := Verify(sr, trusted)
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	return m
}

// trustMap builds a pinned-key map out of a signer's trust root.
func trustMap(t *testing.T, s *Signer) map[string]ed25519.PublicKey {
	t.Helper()
	keys, err := s.TrustRoot(context.Background())
	if err != nil {
		t.Fatalf("TrustRoot: %v", err)
	}
	out := make(map[string]ed25519.PublicKey, len(keys))
	for _, k := range keys {
		raw, err := base64.StdEncoding.DecodeString(k.PublicKey)
		if err != nil {
			t.Fatalf("trust root public key: %v", err)
		}
		out[k.KeyID] = ed25519.PublicKey(raw)
	}
	return out
}

// loadTestKey reads protocol/fixtures/releases/test-signing-key.txt, TEST ONLY
// material labelled as such in that directory's README.
func loadTestKey(t *testing.T) ed25519.PrivateKey {
	t.Helper()
	seed, err := hex.DecodeString(strings.TrimSpace(string(readFile(t, fixturesDir+"/test-signing-key.txt"))))
	if err != nil || len(seed) != ed25519.SeedSize {
		t.Fatalf("test signing key must be %d hex bytes: %v", ed25519.SeedSize, err)
	}
	return ed25519.NewKeyFromSeed(seed)
}

func newSigner(t *testing.T, db *sql.DB) *Signer {
	t.Helper()
	clk := testutil.NewClock()
	return NewSigner(db, t.TempDir()+"/keys", clk.Now)
}

func mustCode(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected %s error, got nil", want)
	}
	if got := problemCode(err); got != want {
		t.Fatalf("error code = %s, want %s (%v)", got, want, err)
	}
}

func mustField(t *testing.T, err error, prefix string) {
	t.Helper()
	if field := problemField(err); !strings.HasPrefix(field, prefix) {
		t.Fatalf("details field = %q, want prefix %q", field, prefix)
	}
}
