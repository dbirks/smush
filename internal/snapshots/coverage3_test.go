package snapshots

// coverage3_test.go pins the key sources, the envelope format and the service wiring: the parts of G-03
// and M4-002 that decide whether a backup can be opened at all, plus the restore selection rules and
// the archive endpoints' own refusals.

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dbirks/smush/internal/httpx"
)

// aeadTagSize is XChaCha20-Poly1305's authentication tag, which sits after the sealed payload.
const aeadTagSize = 16

// covFailingKeySource is a KeySource whose answers are configured by the test.
type covFailingKeySource struct {
	id    string
	key   []byte
	err   error
	byErr error
}

func (c *covFailingKeySource) CurrentKey(context.Context) (string, []byte, error) {
	if c.err != nil {
		return "", nil, c.err
	}
	return c.id, append([]byte(nil), c.key...), nil
}

func (c *covFailingKeySource) KeyByID(_ context.Context, id string) ([]byte, error) {
	if c.byErr != nil {
		return nil, c.byErr
	}
	if id != c.id {
		return nil, httpx.Errorf(httpx.CodeNotFound, "unknown key %q", id)
	}
	return append([]byte(nil), c.key...), nil
}

// covKeyFile writes an obviously synthetic master key file and returns its path.
func covKeyFile(t *testing.T, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "master.key")
	key := make([]byte, keySize)
	for i := range key {
		key[i] = byte(i + 3)
	}
	body := append([]byte(base64.StdEncoding.EncodeToString(key)), '\n')
	if err := os.WriteFile(path, body, mode); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestFileKeySourceRefusesUnusableMaterial pins SEC-01 for the backup key file: it must exist, be
// 0600 (or stricter), hold base64 of exactly 32 bytes, and answer only for its own key id.
func TestFileKeySourceRefusesUnusableMaterial(t *testing.T) {
	ctx := context.Background()
	if _, err := NewFileKeySource("   ", ""); err == nil {
		t.Fatal("an empty key file path was accepted")
	}
	if _, err := NewFileKeySource("/tmp/k", strings.Repeat("k", keyIDMax+1)); err == nil {
		t.Fatal("an over-long key id was accepted")
	}
	src, err := NewFileKeySource("/tmp/whatever", "")
	if err != nil {
		t.Fatal(err)
	}
	if src.id != "master" {
		t.Fatalf("the default key id = %q", src.id)
	}
	// Asking for another id is NOT_FOUND, not a silent fallback to the file at hand.
	if _, err := src.KeyByID(ctx, "master.v7"); err == nil {
		t.Fatal("a file source answered for a version it does not hold")
	} else if p := asProblem(err); p.Code != httpx.CodeNotFound {
		t.Fatalf("err = %v", err)
	}

	// Missing file: UNAVAILABLE (the operator can restore the key from the offline backup).
	missing := filepath.Join(t.TempDir(), "gone.key")
	src, _ = NewFileKeySource(missing, "master")
	if _, _, err := src.CurrentKey(ctx); err == nil {
		t.Fatal("a missing key file was reported as usable")
	} else if p := asProblem(err); p.Code != httpx.CodeUnavailable || !strings.Contains(p.Message, "gone.key") {
		t.Fatalf("err = %v", err)
	}

	// Group-readable file: FORBIDDEN, with the chmod in the message.
	loose := covKeyFile(t, 0o644)
	src, _ = NewFileKeySource(loose, "master")
	if _, err := src.KeyByID(ctx, "master"); err == nil {
		t.Fatal("a group-readable master key was accepted")
	} else if p := asProblem(err); p.Code != httpx.CodeForbidden || !strings.Contains(p.Message, "chmod 0600") {
		t.Fatalf("err = %v", err)
	}

	// Not base64, and base64 with the wrong length: INCOMPATIBLE.
	bad := filepath.Join(t.TempDir(), "bad.key")
	if err := os.WriteFile(bad, []byte("this is not base64 !!"), 0o600); err != nil {
		t.Fatal(err)
	}
	src, _ = NewFileKeySource(bad, "master")
	if _, err := src.KeyByID(ctx, "master"); err == nil {
		t.Fatal("non-base64 key material was accepted")
	} else if p := asProblem(err); p.Code != httpx.CodeIncompatible {
		t.Fatalf("err = %v", err)
	}
	short := filepath.Join(t.TempDir(), "short.key")
	if err := os.WriteFile(short, []byte(base64.StdEncoding.EncodeToString([]byte("too short"))), 0o600); err != nil {
		t.Fatal(err)
	}
	src, _ = NewFileKeySource(short, "master")
	if _, err := src.KeyByID(ctx, "master"); err == nil ||
		!strings.Contains(asProblem(err).Message, "32 key bytes") {
		t.Fatalf("wrong-length key material = %v", err)
	}

	// Good material, re-read on every call: replacing the file takes effect without a restart.
	good := covKeyFile(t, 0o600)
	src, _ = NewFileKeySource(good, "v9")
	id, key, err := src.CurrentKey(ctx)
	if err != nil || id != "v9" || len(key) != keySize {
		t.Fatalf("CurrentKey = %q, %d bytes, %v", id, len(key), err)
	}
	first := append([]byte(nil), key...)
	if err := os.WriteFile(good, []byte(base64.StdEncoding.EncodeToString(make([]byte, keySize))), 0o600); err != nil {
		t.Fatal(err)
	}
	_, second, err := src.CurrentKey(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(first, second) {
		t.Fatal("the key source cached the key file")
	}
	// A directory named like a key file is an I/O error, not a missing key.
	dirKey := filepath.Join(t.TempDir(), "adir.key")
	if err := os.Mkdir(dirKey, 0o700); err != nil {
		t.Fatal(err)
	}
	src, _ = NewFileKeySource(dirKey, "master")
	if _, err := src.KeyByID(ctx, "master"); err == nil {
		t.Fatal("reading a directory as a key file succeeded")
	}
}

// TestStaticKeySourceAndRotation pins the in-memory source used by the CLI and the rotation path: old
// versions stay openable while they are supplied, and unknown ids are refused.
func TestStaticKeySourceAndRotation(t *testing.T) {
	ctx := context.Background()
	if _, err := NewStaticKeySource("v1", make([]byte, 31), nil); err == nil {
		t.Fatal("short key material was accepted")
	}
	if _, err := NewStaticKeySource("", make([]byte, keySize), nil); err == nil {
		t.Fatal("an empty key id was accepted")
	}
	if _, err := NewStaticKeySource(strings.Repeat("x", keyIDMax+1), make([]byte, keySize), nil); err == nil {
		t.Fatal("an over-long key id was accepted")
	}
	old := make([]byte, keySize)
	old[0] = 9
	tooShort := make([]byte, 4)
	live := bytes.Repeat([]byte{5}, keySize)
	src, err := NewStaticKeySource("v2", live, map[string][]byte{"v1": old, "broken": tooShort})
	if err != nil {
		t.Fatal(err)
	}
	id, key, err := src.CurrentKey(ctx)
	if err != nil || id != "v2" || len(key) != keySize {
		t.Fatalf("CurrentKey = %q %v", id, err)
	}
	// The returned slice is a copy: zeroing it must not touch the source.
	zero(key)
	_, again, err := src.CurrentKey(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(again, make([]byte, keySize)) || !bytes.Equal(again, live) {
		t.Fatal("CurrentKey exposed or lost the stored key")
	}
	if bytes.Equal(again, live) && &again[0] == &live[0] {
		t.Fatal("CurrentKey returned the live buffer")
	}
	if k, err := src.KeyByID(ctx, "v1"); err != nil || k[0] != 9 {
		t.Fatalf("the retired key version was not openable: %v", err)
	}
	for _, id := range []string{"v3", "broken", ""} {
		if _, err := src.KeyByID(ctx, id); err == nil {
			t.Fatalf("KeyByID(%q) succeeded", id)
		} else if p := asProblem(err); p.Code != httpx.CodeNotFound {
			t.Fatalf("KeyByID(%q) = %v", id, err)
		}
	}
	// A key id echoed back in an error is bounded and flattened (it is caller-controlled).
	longID := strings.Repeat("a", 200) + "\n\r"
	_, err = src.KeyByID(ctx, longID)
	if err == nil {
		t.Fatal("an absurd key id was accepted")
	}
	if got := asProblem(err).Message; strings.Contains(got, "\n") || len(got) > 400 {
		t.Fatalf("the redacted id was not bounded/flattened: %q", got)
	}
	if got := redactID("short"); got != "short" {
		t.Fatalf("redactID changed a short id: %q", got)
	}
}

// TestVaultKeySourceVersions pins the version↔id mapping and the keyring reader (M4-007).
func TestVaultKeySourceVersions(t *testing.T) {
	if _, err := NewVaultKeySource("  "); err == nil {
		t.Fatal("an empty data dir was accepted")
	}
	for n, want := range map[int]string{1: "master", 2: "master.v2", 1000000: "master.v1000000"} {
		got, err := KeyIDForVersion(n)
		if err != nil || got != want {
			t.Fatalf("KeyIDForVersion(%d) = %q, %v", n, got, err)
		}
	}
	for _, n := range []int{0, -1, 1000001} {
		if _, err := KeyIDForVersion(n); err == nil {
			t.Fatalf("KeyIDForVersion(%d) accepted", n)
		}
	}
	for id, want := range map[string]int{"master": 1, "master.v2": 2, "master.v99": 99} {
		n, err := versionForKeyID(id)
		if err != nil || n != want {
			t.Fatalf("versionForKeyID(%q) = %d, %v", id, n, err)
		}
	}
	for _, id := range []string{"", "other", "master.v", "master.v1", "master.v0", "master.vx", "master.v1000001"} {
		if _, err := versionForKeyID(id); err == nil {
			t.Fatalf("versionForKeyID(%q) accepted", id)
		}
	}

	dir := t.TempDir()
	src, err := NewVaultKeySource(dir)
	if err != nil {
		t.Fatal(err)
	}
	// No keyring yet: version 1, so a first backup and bootstrapping can interleave.
	if n, err := src.activeVersion(); err != nil || n != 1 {
		t.Fatalf("activeVersion with no keyring = %d, %v", n, err)
	}
	ctx := context.Background()
	if _, _, err := src.CurrentKey(ctx); err == nil {
		t.Fatal("CurrentKey succeeded with no key file")
	}
	t.Setenv("SMUSH_MASTER_KEY_FILE", "")
	writeKeyringFile(t, filepath.Join(dir, "keys"), 3, bytes.Repeat([]byte{7}, keySize))
	if n, err := src.activeVersion(); err != nil || n != 3 {
		t.Fatalf("activeVersion = %d, %v", n, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "keys", "master.v4.key"),
		append([]byte(base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{8}, keySize))), '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := src.KeyByID(ctx, "master.v4"); err != nil {
		t.Fatalf("KeyByID of a retained version: %v", err)
	}
	if _, err := src.KeyByID(ctx, "master.v11"); err == nil {
		t.Fatal("KeyByID invented a version the ring does not hold")
	}
	// A VERSION file that is not a number, and one that is not readable.
	for _, body := range []string{"", "zero", "0", "-3", "3.5"} {
		if err := os.WriteFile(filepath.Join(dir, "keys", "VERSION"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := src.activeVersion(); err == nil {
			t.Fatalf("VERSION %q was accepted", body)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "keys", "VERSION"), []byte("3\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(dir, "keys", "VERSION"), 0o000); err != nil {
		t.Fatal(err)
	}
	if os.Geteuid() != 0 {
		if _, err := src.activeVersion(); err == nil {
			t.Fatal("an unreadable VERSION file was accepted")
		}
		_ = os.Chmod(filepath.Join(dir, "keys", "VERSION"), 0o600)
	}
	// SMUSH_MASTER_KEY_FILE pins the source to version 1 of the named file, as internal/vault does.
	envKey := covKeyFile(t, 0o600)
	t.Setenv("SMUSH_MASTER_KEY_FILE", envKey)
	id, key, err := src.CurrentKey(ctx)
	if err != nil || id != "master" || len(key) != keySize {
		t.Fatalf("env CurrentKey = %q, %v", id, err)
	}
	if _, err := src.KeyByID(ctx, "master"); err != nil {
		t.Fatalf("env KeyByID: %v", err)
	}
	if _, err := src.KeyByID(ctx, "master.v3"); err == nil {
		t.Fatal("the env source opened a version it cannot hold")
	}
	if n, err := src.activeVersion(); err != nil || n != 1 {
		t.Fatalf("the env source must report version 1, got %d, %v", n, err)
	}
	t.Setenv("SMUSH_MASTER_KEY_FILE", filepath.Join(t.TempDir(), "absent.key"))
	if _, _, err := src.CurrentKey(ctx); err == nil {
		t.Fatal("an env key source with a missing file succeeded")
	}
	// The versioned file names themselves.
	if got := src.keyPath(1); !strings.HasSuffix(got, "master.key") {
		t.Fatalf("keyPath(1) = %s", got)
	}
	if got := src.keyPath(4); !strings.HasSuffix(got, "master.v4.key") {
		t.Fatalf("keyPath(4) = %s", got)
	}
}

// TestSealAndOpenEnvelopePinsIdentity is the M4-002 core: the envelope authenticates its header, so
// any change to the recorded identity, key id or payload makes the export refuse to open.
func TestSealAndOpenEnvelopePinsIdentity(t *testing.T) {
	ctx := context.Background()
	ks := &covFailingKeySource{id: "cov-key", key: bytes.Repeat([]byte{2}, keySize)}
	ident := envIdentity{V: identityVersion, ServerID: "srv", AppID: "app", BackupID: "bk", Kind: KindData, Format: dataFormat}
	plain := []byte("payload bytes")

	if _, err := seal(ctx, nil, plain, ident); err == nil {
		t.Fatal("sealing without a key source succeeded")
	}
	if _, err := seal(ctx, &covFailingKeySource{err: errors.New("ring is down")}, plain, ident); err == nil {
		t.Fatal("sealing with a failing key source succeeded")
	}
	if _, err := seal(ctx, &covFailingKeySource{id: "", key: plain}, plain, ident); err == nil {
		t.Fatal("sealing with an unusable key id succeeded")
	}
	if _, err := seal(ctx, &covFailingKeySource{id: strings.Repeat("k", keyIDMax+1), key: plain}, plain, ident); err == nil {
		t.Fatal("sealing with an over-long key id succeeded")
	}
	for _, bad := range []envIdentity{
		{V: 0, ServerID: "s", AppID: "a", BackupID: "b", Kind: "data", Format: "f"},
		{V: identityVersion, ServerID: "", AppID: "a", BackupID: "b", Kind: "data", Format: "f"},
		{V: identityVersion, ServerID: "s", AppID: "", BackupID: "b", Kind: "data", Format: "f"},
		{V: identityVersion, ServerID: "s", AppID: "a", BackupID: "", Kind: "data", Format: "f"},
		{V: identityVersion, ServerID: "s", AppID: "a", BackupID: "b", Kind: "", Format: "f"},
		{V: identityVersion, ServerID: "s", AppID: "a", BackupID: "b", Kind: "data", Format: ""},
	} {
		if _, err := seal(ctx, ks, plain, bad); err == nil {
			t.Fatalf("an incomplete identity was sealed: %+v", bad)
		}
	}
	if _, err := deriveKey(bytes.Repeat([]byte{1}, 8), make([]byte, saltSize)); err == nil {
		t.Fatal("deriveKey accepted short master material")
	}

	env, err := seal(ctx, ks, plain, ident)
	if err != nil {
		t.Fatalf("seal: %v", err)
	}
	got, keyID, gotIdent, err := openEnvelope(ctx, ks, env, 1<<20)
	if err != nil {
		t.Fatalf("openEnvelope: %v", err)
	}
	if !bytes.Equal(got, plain) || keyID != "cov-key" || gotIdent != ident {
		t.Fatalf("round trip mismatch: %q %q %+v", got, keyID, gotIdent)
	}

	// A tampered payload, header or identity all fail authentication.
	for _, mut := range []struct {
		name string
		fn   func(b []byte)
	}{
		{"payload", func(b []byte) { b[len(b)-1] ^= 0xff }},
		{"salt", func(b []byte) { b[len(magic)+3+7] ^= 0xff }},
		{"identity", func(b []byte) {
			// Flip a byte inside the bound identity JSON in the header. (Setting the last
			// byte, the random AEAD tag, was a no-op one run in 256.)
			m, err := ident.identityJSON()
			if err != nil {
				t.Fatal(err)
			}
			i := bytes.Index(b, m)
			if i < 0 {
				t.Fatal("identity JSON not found in the envelope header")
			}
			b[i+len(m)/2] ^= 0x01
		}},
	} {
		cdup := append([]byte(nil), env...)
		mut.fn(cdup)
		if _, _, _, err := openEnvelope(ctx, ks, cdup, 1<<20); err == nil {
			t.Fatalf("a tampered %s opened", mut.name)
		}
	}

	// Missing key for the recorded id is surfaced, not treated as tampering.
	if _, _, _, err := openEnvelope(ctx, &covFailingKeySource{id: "other", key: ks.key}, env, 1<<20); err == nil {
		t.Fatal("an envelope opened under a key source that lacks its id")
	}
	if _, _, _, err := openEnvelope(ctx, nil, env, 1<<20); err == nil {
		t.Fatal("openEnvelope without a key source succeeded")
	}
	// The declared plaintext size is checked against the limit before decryption.
	if _, _, _, err := openEnvelope(ctx, ks, env, 4); err == nil {
		t.Fatal("an envelope over the payload limit opened")
	} else if p := asProblem(err); p.Code != httpx.CodeQuota {
		t.Fatalf("err = %v", err)
	}
	// Truncated envelopes are refused rather than panicking.
	for _, cut := range []int{0, len(magic) + 1, len(magic) + 4, len(env) - 4} {
		if _, _, _, err := openEnvelope(ctx, ks, env[:cut], 1<<20); err == nil {
			t.Fatalf("a truncated envelope opened at %d bytes", cut)
		}
	}
	// The header parser reports each malformed shape.
	bad := append([]byte(nil), env...)
	bad[len(magic)] = 1
	if _, _, err := parseHeader(bad); err == nil || !strings.Contains(err.Error(), "version 1") {
		t.Fatalf("v1 envelope = %v", err)
	}
	bad = append([]byte(nil), env...)
	bad[len(magic)] = 9
	if _, _, err := parseHeader(bad); err == nil || !strings.Contains(err.Error(), "version 9") {
		t.Fatalf("unknown version = %v", err)
	}
	bad = append([]byte(nil), env...)
	bad[len(magic)+1] = 7
	if _, _, err := parseHeader(bad); err == nil || !strings.Contains(err.Error(), "transform") {
		t.Fatalf("unknown transform = %v", err)
	}
	bad = append([]byte(nil), env...)
	bad[len(magic)+2] = 0
	if _, _, err := parseHeader(bad); err == nil {
		t.Fatal("a zero-length key id parsed")
	}
	bad = append([]byte("NOTSMUSHBK"), env...)[:len(env)]
	if _, _, err := parseHeader(bad); err == nil || !strings.Contains(err.Error(), "not a Smush encrypted export") {
		t.Fatalf("foreign magic = %v", err)
	}
	if _, _, err := parseHeader([]byte("SMUSHBK")); err == nil || !strings.Contains(err.Error(), "truncated") {
		t.Fatalf("short envelope = %v", err)
	}
	// The manifest sits between the fixed header and the AEAD tag, so corrupting its last byte is a
	// parse failure rather than an authentication failure.
	raw := append([]byte(nil), env...)
	raw[len(raw)-(len(plain)+aeadTagSize+1)] = '!'
	if _, _, err := parseHeader(raw); err == nil || !strings.Contains(err.Error(), "not valid JSON") {
		t.Fatalf("a corrupt manifest = %v", err)
	}
}
