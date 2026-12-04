package snapshots

import (
	"bytes"
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/audit"
	"github.com/dbirks/smush/internal/vault"
)

// writeKeyringFile lays down one vault keyring version file (0600) and the VERSION marker.
func writeKeyringFile(t *testing.T, keysDir string, version int, key []byte) {
	t.Helper()
	if err := os.MkdirAll(keysDir, 0o700); err != nil {
		t.Fatal(err)
	}
	name := "master.key"
	if version > 1 {
		name = "master.v" + strconv.Itoa(version) + ".key"
	}
	enc := append([]byte(base64.StdEncoding.EncodeToString(key)), '\n')
	if err := os.WriteFile(filepath.Join(keysDir, name), enc, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(keysDir, "VERSION"), []byte(strconv.Itoa(version)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

// TestBackupKeyFollowsVaultRotation (M4-007): the backup key source tracks the vault keyring —
// backups created after a rotation are sealed under the new key version and record it in the
// envelope, older backups still decrypt with the version they recorded, and retiring the old key
// file breaks only the old backups. The source is stateless, so the "restart" case is a fresh
// instance over the same directory.
func TestBackupKeyFollowsVaultRotation(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	dir := t.TempDir()
	keysDir := filepath.Join(dir, "keys")
	key1 := make([]byte, keySize)
	for i := range key1 {
		key1[i] = byte(17 + i)
	}
	writeKeyringFile(t, keysDir, 1, key1)

	src, err := NewVaultKeySource(dir)
	if err != nil {
		t.Fatal(err)
	}
	id, key, err := src.CurrentKey(ctx)
	if err != nil {
		t.Fatalf("CurrentKey before rotation: %v", err)
	}
	if id != "master" || !bytes.Equal(key, key1) {
		t.Fatalf("active key before rotation = %q / %x, want master / v1 material", id, key)
	}

	svc, err := New(Options{
		DB: e.db, Objects: e.objs, Apps: e.apps, Keys: src, Generations: e.gens,
		Audit: audit.New(e.db, e.clk.Now), Now: e.clk.Now, ServerID: e.serverID,
	})
	if err != nil {
		t.Fatal(err)
	}
	app := e.app("com.example.rotation")
	e.kv(app, "note/1", map[string]any{"body": "rotation-marker-0004"})
	old, err := svc.CreateData(ctx, app, "tester", true)
	if err != nil {
		t.Fatalf("CreateData under v1: %v", err)
	}
	if old.KeyID() != "master" {
		t.Fatalf("pre-rotation backup recorded key id %q, want master", old.KeyID())
	}

	// Rotate through the real vault: creates master.v2.key, re-encrypts secrets, updates VERSION,
	// and retains the v1 file.
	vaultSvc, err := vault.Open(e.db, dir, e.clk.Now)
	if err != nil {
		t.Fatalf("vault.Open: %v", err)
	}
	if err := vaultSvc.Rotate(ctx); err != nil {
		t.Fatalf("vault.Rotate: %v", err)
	}
	raw2, err := os.ReadFile(filepath.Join(keysDir, "master.v2.key"))
	if err != nil {
		t.Fatal(err)
	}
	key2, err := base64.StdEncoding.DecodeString(string(bytes.TrimSpace(raw2)))
	if err != nil || len(key2) != keySize {
		t.Fatalf("master.v2.key = %q / %v", raw2, err)
	}

	// The same source instance now reports the new active version without a restart, and a fresh
	// instance (restart) agrees.
	id, key, err = src.CurrentKey(ctx)
	if err != nil {
		t.Fatalf("CurrentKey after rotation: %v", err)
	}
	if id != "master.v2" || !bytes.Equal(key, key2) {
		t.Fatalf("active key after rotation = %q, want master.v2 with the new material", id)
	}
	src2, err := NewVaultKeySource(dir)
	if err != nil {
		t.Fatal(err)
	}
	id2, key2r, err := src2.CurrentKey(ctx)
	if err != nil || id2 != "master.v2" || !bytes.Equal(key2r, key2) {
		t.Fatalf("restarted source = %q / %v, want master.v2", id2, err)
	}

	// New backups seal under the current version and record it in the header.
	e.clk.Advance(time.Hour)
	cur, err := svc.CreateData(ctx, app, "tester", true)
	if err != nil {
		t.Fatalf("CreateData under v2: %v", err)
	}
	if cur.KeyID() != "master.v2" {
		t.Fatalf("post-rotation backup recorded key id %q, want master.v2", cur.KeyID())
	}
	if cur.KeyID() == old.KeyID() {
		t.Fatal("rotation changed nothing: both backups record the same key id")
	}

	// Both generations of backups still restore: the old one with its recorded v1 key.
	if _, err := svc.PlanRestore(ctx, old.ID, nil); err != nil {
		t.Fatalf("pre-rotation backup no longer decrypts after rotation: %v", err)
	}
	if _, err := svc.PlanRestore(ctx, cur.ID, nil); err != nil {
		t.Fatalf("post-rotation backup does not decrypt: %v", err)
	}

	// Retiring the old key file breaks only the old backups, with a clear key-id error.
	if err := os.Remove(filepath.Join(keysDir, "master.key")); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.PlanRestore(ctx, cur.ID, nil); err != nil {
		t.Fatalf("v2 backup broke when the v1 key was retired: %v", err)
	}
	if _, err := svc.PlanRestore(ctx, old.ID, nil); err == nil {
		t.Fatal("a pre-rotation backup decrypted after its key version was retired")
	} else if p := asProblem(err); p.Code != "UNAVAILABLE" || !strings.Contains(p.Message, "master.key") {
		t.Fatalf("retired key error = %v (want UNAVAILABLE naming the missing master key file)", err)
	}
}

// TestVaultKeySourceHonoursEnvKeyFile: SMUSH_MASTER_KEY_FILE pins the source to version 1 of the
// named file, exactly as internal/vault does; rotated ids are unknown to it.
func TestVaultKeySourceHonoursEnvKeyFile(t *testing.T) {
	t.Setenv(masterKeyEn, filepath.Join(t.TempDir(), "env-master.key"))
	key := make([]byte, keySize)
	for i := range key {
		key[i] = byte(90 - i)
	}
	if err := os.WriteFile(os.Getenv(masterKeyEn), append([]byte(base64.StdEncoding.EncodeToString(key)), '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	src, err := NewVaultKeySource(t.TempDir()) // dataDir is irrelevant under the env source
	if err != nil {
		t.Fatal(err)
	}
	id, got, err := src.CurrentKey(context.Background())
	if err != nil {
		t.Fatalf("CurrentKey: %v", err)
	}
	if id != "master" || !bytes.Equal(got, key) {
		t.Fatalf("env source = %q / %x, want master / the file's key", id, got)
	}
	if _, err := src.KeyByID(context.Background(), "master.v2"); err == nil {
		t.Fatal("the env key source resolved a rotated key id")
	}
}
