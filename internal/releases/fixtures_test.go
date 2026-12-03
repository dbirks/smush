package releases

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/httpx"
)

// fixturesDir holds the golden, cross-language fixtures (Go/TS/Swift/Kotlin all
// consume them). Regenerate with SMUSH_UPDATE_FIXTURES=1 go test -run TestGolden.
const fixturesDir = "../../protocol/fixtures/releases"

// fixtureSeed is the TEST ONLY key seed: derived from a public label so that
// regeneration is reproducible without a random source. It is not a secret.
func fixtureSeed() []byte {
	return hashBytes([]byte("smush:test-signing-key:v1:TEST ONLY"))[:ed25519.SeedSize]
}

func fixtureManifest() *Manifest {
	return &Manifest{
		SchemaVersion:     1,
		AppID:             "com.example.idea-inbox",
		AppUUID:           testAppUUID(),
		DisplayName:       "Idea Inbox",
		Generation:        12,
		ParentGeneration:  int64Ptr(11),
		RuntimeRange:      ">=1.0.0 <2.0.0",
		SDKVersion:        "1.0.0",
		UIProtocolVersion: 1,
		Targets:           []string{"android", "ios", "preview", "watchos"},
		EntryKind:         "react",
		EntryObject:       fakeHash("entry.js"),
		EntryBytes:        102400,
		Assets: []Asset{
			{Path: "data/seed-notes.json", Hash: fakeHash("seed-notes.json"), Bytes: 3072},
			{Path: "icon.png", Hash: fakeHash("icon.png"), Bytes: 2048},
		},
		RequestedCapabilities: []string{"storage.local", "voice.dictate"},
		StorageSchemaVersion:  1,
		ConfigSchema:          json.RawMessage(`{"type":"object","properties":{"weekly":{"type":"boolean"}}}`),
		Backend:               &Backend{Kind: "wasm-js", Object: fakeHash("backend.js")},
		SourceObject:          fakeHash("source.tar"),
		CreatedAt:             "2026-12-03T00:00:00Z",
	}
}

// fixtureFiles returns every golden fixture keyed by file name.
func fixtureFiles(t *testing.T) map[string][]byte {
	t.Helper()
	priv := ed25519.NewKeyFromSeed(fixtureSeed())
	pub := priv.Public().(ed25519.PublicKey)
	m := fixtureManifest()
	mustValid(t, m)
	canonical := mustCanonical(t, m)

	sr := SignedRelease{
		Manifest:  string(canonical),
		Signature: base64.StdEncoding.EncodeToString(ed25519.Sign(priv, canonical)),
		KeyID:     KeyID(pub),
		Alg:       Alg,
	}
	signed := mustMarshalIndent(sr)

	tampered := sr
	tampered.Manifest = string(tamper(canonical))
	tamperedJSON := mustMarshalIndent(tampered)

	bad := fixtureManifest()
	bad.Assets[0].Path = "../escape"
	mustMarshalIndent(bad) // keeps the field order identical
	return map[string][]byte{
		"test-signing-key.txt":          []byte(hex.EncodeToString(fixtureSeed()) + "\n"),
		"manifest-valid.json":           mustMarshalIndent(m),
		"manifest-valid.canonical.json": canonical,
		"manifest-valid.signed.json":    signed,
		"manifest-tampered.signed.json": tamperedJSON,
		"manifest-bad-path.json":        mustMarshalIndent(bad),
	}
}

// mustMarshalIndent returns pretty JSON with a trailing newline.
func mustMarshalIndent(v any) []byte {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		panic(err)
	}
	return append(b, '\n')
}

// tamper flips one digit inside the canonical text, keeping it valid JSON and
// schema-valid so that only the signature can catch it.
func tamper(canonical []byte) []byte {
	out := append([]byte(nil), canonical...)
	at := bytes.Index(out, []byte(`"entryBytes":`))
	if at < 0 {
		panic("fixture: no entryBytes")
	}
	i := at + len(`"entryBytes":`)
	if out[i] == '9' {
		out[i] = '8'
	} else {
		out[i] = out[i] + 1
	}
	return out
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return b
}

// schemaSourcePath is the authoritative schema the embedded copy must match.
const schemaSourcePath = "../../protocol/schemas/manifest.v1.json"

func TestSchemaCopyIsUpToDate(t *testing.T) {
	want := readFile(t, schemaSourcePath)
	got := readFile(t, "manifest.schema.json")
	if !bytes.Equal(want, got) {
		t.Fatal("internal/releases/manifest.schema.json differs from protocol/schemas/manifest.v1.json; copy it")
	}
}

func TestGoldenFixtures(t *testing.T) {
	update := os.Getenv("SMUSH_UPDATE_FIXTURES") != ""
	files := fixtureFiles(t)
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	// deterministic iteration order in the failure output
	slices.Sort(names)
	for _, name := range names {
		want := files[name]
		path := filepath.Join(fixturesDir, name)
		if update {
			if err := os.WriteFile(path, want, 0o644); err != nil {
				t.Fatalf("write %s: %v", path, err)
			}
			continue
		}
		got := readFile(t, path)
		if !bytes.Equal(got, want) {
			t.Errorf("fixture %s is stale; regenerate with SMUSH_UPDATE_FIXTURES=1\n got: %s\nwant: %s", name, got, want)
		}
	}
}

// TestFixturesCrossLanguage checks what another language's implementation must
// reproduce: canonical bytes, signature over them, tamper and path failures.
func TestFixturesCrossLanguage(t *testing.T) {
	ctx := context.Background()
	priv := loadTestKey(t)
	if want := hex.EncodeToString(fixtureSeed()); !strings.EqualFold(string(readFile(t, fixturesDir+"/test-signing-key.txt")), want+"\n") {
		t.Fatalf("test key file content drift")
	}
	if !priv.Public().(ed25519.PublicKey).Equal(ed25519.NewKeyFromSeed(fixtureSeed()).Public().(ed25519.PublicKey)) {
		t.Fatal("test key mismatch")
	}

	readme := string(readFile(t, fixturesDir+"/README.md"))
	if !strings.Contains(readme, "TEST ONLY") {
		t.Fatal("fixture README must label the key TEST ONLY")
	}

	canonical := readFile(t, fixturesDir+"/manifest-valid.canonical.json")
	if bytes.HasSuffix(canonical, []byte("\n")) {
		t.Error("canonical fixture must not end with a newline")
	}
	pretty := readFile(t, fixturesDir+"/manifest-valid.json")
	var m Manifest
	if err := json.Unmarshal(pretty, &m); err != nil {
		t.Fatalf("manifest-valid.json: %v", err)
	}
	if got := mustCanonical(t, &m); !bytes.Equal(got, canonical) {
		t.Errorf("canonical fixture differs from canonicalising manifest-valid.json:\n got: %s\nwant: %s", got, canonical)
	}

	// The DB-backed signer, fed the same key file, must produce the fixture
	// signature: the key file format is part of the contract.
	db := newDB(t)
	keys := t.TempDir() + "/keys"
	if err := os.MkdirAll(keys, 0o700); err != nil {
		t.Fatal(err)
	}
	keyID := KeyID(priv.Public().(ed25519.PublicKey))
	if err := os.WriteFile(filepath.Join(keys, keyID+KeyFileSuffix),
		append([]byte(base64.StdEncoding.EncodeToString(priv)), '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx,
		`INSERT INTO signing_keys (key_id, public_key, private_ref, status, created_at, rotated_from)
		 VALUES (?, ?, ?, 'active', '2026-12-03T00:00:00Z', NULL)`,
		keyID, base64.StdEncoding.EncodeToString(priv.Public().(ed25519.PublicKey)), keyID+KeyFileSuffix); err != nil {
		t.Fatalf("insert signing key: %v", err)
	}
	s := NewSigner(db, keys, func() time.Time { return time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC) })

	signed := readFile(t, fixturesDir+"/manifest-valid.signed.json")
	sr, err := ParseSignedRelease(signed)
	if err != nil {
		t.Fatalf("ParseSignedRelease: %v", err)
	}
	if got, want, err := s.Sign(ctx, []byte(sr.Manifest)); err != nil || got != sr.Signature || want != sr.KeyID {
		t.Errorf("Sign with fixture key = %q/%q/%v, want %q/%q", got, want, err, sr.Signature, sr.KeyID)
	}
	mustVerify(t, sr, map[string]ed25519.PublicKey{sr.KeyID: priv.Public().(ed25519.PublicKey)})

	// Tampered manifest: same signature, one byte of text changed.
	tsr, err := ParseSignedRelease(readFile(t, fixturesDir+"/manifest-tampered.signed.json"))
	if err != nil {
		t.Fatalf("tampered fixture: %v", err)
	}
	if tsr.Signature != sr.Signature {
		t.Error("tampered fixture must reuse the original signature")
	}
	if _, err := Verify(tsr, map[string]ed25519.PublicKey{tsr.KeyID: priv.Public().(ed25519.PublicKey)}); err == nil {
		t.Fatal("tampered manifest must fail verification")
	} else if code := problemCode(err); code != httpx.CodeUnauthenticated {
		t.Errorf("tampered failure code = %s, want %s", code, httpx.CodeUnauthenticated)
	}

	// Path traversal fixture.
	var bad Manifest
	if err := json.Unmarshal(readFile(t, fixturesDir+"/manifest-bad-path.json"), &bad); err != nil {
		t.Fatalf("manifest-bad-path.json: %v", err)
	}
	err = ValidateManifest(&bad)
	if err == nil {
		t.Fatal("asset path ../escape must be rejected")
	}
	if code := problemCode(err); code != httpx.CodeInvalidArgument {
		t.Errorf("bad path code = %s, want %s", code, httpx.CodeInvalidArgument)
	}
	if field := problemField(err); !strings.HasPrefix(field, "assets[") {
		t.Errorf("bad path field = %q, want assets[n].path", field)
	}
}

func problemCode(err error) string {
	var p *httpx.Problem
	if errors.As(err, &p) {
		return p.Code
	}
	return ""
}

func problemField(err error) string {
	var p *httpx.Problem
	if errors.As(err, &p) {
		return p.Details["field"].(string)
	}
	return ""
}

func TestHashBytesMatchesManifest(t *testing.T) {
	m := fixtureManifest()
	c := mustCanonical(t, m)
	hash := ManifestHash(c)
	if !strings.HasPrefix(hash, "sha256:") || len(hash) != len("sha256:")+64 {
		t.Fatalf("hash format: %q", hash)
	}
	if ManifestHash(c) != hash {
		t.Fatal("ManifestHash not deterministic")
	}
}
