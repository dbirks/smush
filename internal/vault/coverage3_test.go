package vault

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/testutil"
)

// cov2Ciphertext reads the stored blob of one secret version.
func cov2Ciphertext(t *testing.T, v *Vault, name string, version int) []byte {
	t.Helper()
	var blob []byte
	if err := v.db.QueryRow(`SELECT ciphertext FROM secrets WHERE name = ? AND version = ?`, name, version).Scan(&blob); err != nil {
		t.Fatalf("read ciphertext for %s v%d: %v", name, version, err)
	}
	return blob
}

// cov2KeyVersions lists the key versions referenced by the stored secrets, ordered by name/version.
func cov2KeyVersions(t *testing.T, v *Vault) []int {
	t.Helper()
	rows, err := v.db.Query(`SELECT key_version FROM secrets ORDER BY name, version`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []int
	for rows.Next() {
		var n int
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		out = append(out, n)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// cov2RowCount reports how many secret rows are persisted.
func cov2RowCount(t *testing.T, v *Vault) int {
	t.Helper()
	var n int
	if err := v.db.QueryRow(`SELECT COUNT(*) FROM secrets`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestOpenRejectsNilDatabase(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	_, err := Open(nil, dir, testutil.NewClock().Now)
	if errCode(err) != httpx.CodeInternal {
		t.Fatalf("Open(nil db) = %v, want an INTERNAL problem", err)
	}
	if !strings.Contains(err.Error(), "nil database") {
		t.Fatalf("error = %v, want it to name the nil database", err)
	}
	// Arguments are validated before the keyring is bootstrapped: no half-created data dir.
	if _, statErr := os.Stat(filepath.Join(dir, "keys")); !errors.Is(statErr, fs.ErrNotExist) {
		t.Fatalf("Open bootstrapped keys under a nil database: %v", statErr)
	}
}

// TestResolveRefusesRotatedRowUnderEnvKeySource drives the one decryptLocked branch that is not a
// missing-key error: an env-sourced ring has no version 2 to open a rotated row with.
func TestResolveRefusesRotatedRowUnderEnvKeySource(t *testing.T) {
	v, _ := openTestVault(t)
	ctx := context.Background()
	if _, err := v.Set(ctx, "rotated", []byte("fake-rotated-value")); err != nil {
		t.Fatal(err)
	}
	if err := v.Rotate(ctx); err != nil {
		t.Fatal(err)
	}
	if vers := cov2KeyVersions(t, v); len(vers) != 1 || vers[0] != 2 {
		t.Fatalf("key_version after rotate = %v, want [2]", vers)
	}

	keyPath := filepath.Join(t.TempDir(), "boot.key")
	cov2Write(t, keyPath, 0o600, fakeKeyFile(t, 21))
	t.Setenv("SMUSH_MASTER_KEY_FILE", keyPath)
	env, err := Open(v.db, t.TempDir(), testutil.NewClock().Now)
	if err != nil {
		t.Fatalf("Open with env key: %v", err)
	}
	_, err = env.Resolve(ctx, "rotated")
	if errCode(err) != httpx.CodeInternal {
		t.Fatalf("Resolve of a rotated row under an env key = %v, want INTERNAL", err)
	}
	if !strings.Contains(err.Error(), "master key version 2 unavailable") {
		t.Fatalf("error = %v, want it to name the unavailable key version", err)
	}
	var missing *ErrKeyMissing
	if errors.As(err, &missing) {
		t.Fatalf("env ring invented a restorable backup key: %v", err)
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/admin/secrets", nil)
	httpx.WriteError(rec, req, err)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	if body := rec.Body.String(); strings.Contains(body, "rotated") || strings.Contains(body, "master key") {
		t.Fatalf("internal detail echoed to the client: %s", body)
	}
}

func TestResolveRejectsTruncatedRecord(t *testing.T) {
	v, _ := openTestVault(t)
	ctx := context.Background()
	if _, err := v.Set(ctx, "short", []byte("fake-short-value")); err != nil {
		t.Fatal(err)
	}
	for _, blob := range [][]byte{{}, {0x01, 0x02, 0x03}, bytes.Repeat([]byte{0xab}, 8)} {
		if _, err := v.db.Exec(`UPDATE secrets SET ciphertext = ? WHERE name = 'short'`, blob); err != nil {
			t.Fatal(err)
		}
		_, err := v.Resolve(ctx, "short")
		if errCode(err) != httpx.CodeInternal {
			t.Fatalf("Resolve of a %d-byte record = %v, want INTERNAL", len(blob), err)
		}
		if !strings.Contains(err.Error(), "record is corrupt") {
			t.Fatalf("error = %v, want the corrupt-record diagnosis", err)
		}
	}
	// The refusal happens before the key is consulted for a nonce length, so rotation cannot
	// accidentally re-seal garbage and bless it as valid ciphertext.
	if err := v.Rotate(ctx); err == nil {
		t.Fatal("Rotate re-sealed a corrupt record")
	}
}

func TestSetRejectsEmptyValue(t *testing.T) {
	v, _ := openTestVault(t)
	ctx := context.Background()
	for _, value := range [][]byte{nil, {}} {
		got, err := v.Set(ctx, "empty.ok", value)
		if errCode(err) != httpx.CodeInvalidArgument || got != 0 {
			t.Fatalf("Set(empty) = (%d, %v), want (0, INVALID_ARGUMENT)", got, err)
		}
		if !strings.Contains(err.Error(), "must not be empty") {
			t.Fatalf("error = %v, want the empty-value diagnosis", err)
		}
	}
	if n := cov2RowCount(t, v); n != 0 {
		t.Fatalf("stored rows = %d, want 0", n)
	}
	// Exactly at the limit is still accepted, so the bound is inclusive.
	if _, err := v.Set(ctx, "max.ok", make([]byte, MaxValueSize)); err != nil {
		t.Fatalf("Set at MaxValueSize: %v", err)
	}
}

func TestSecretNameBounds(t *testing.T) {
	v, _ := openTestVault(t)
	ctx := context.Background()
	valid := []string{"a", "9", "z9", "a.b_c-d", "db.password", strings.Repeat("k", 64)}
	for _, name := range valid {
		if _, err := v.Set(ctx, name, []byte("fake-name-value")); err != nil {
			t.Errorf("Set(%q): %v, want acceptance", name, err)
		}
	}
	invalid := []string{
		"", "A", "aB", "-", ".x", "_x", "a b", "a/b", "a\\b", "a\nb", "über",
		strings.Repeat("k", 65), "x:" + strings.Repeat("y", 10), "a\xff",
	}
	for _, name := range invalid {
		if _, err := v.Set(ctx, name, []byte("v")); errCode(err) != httpx.CodeInvalidArgument {
			t.Errorf("Set(%q) = %v, want INVALID_ARGUMENT", name, err)
		}
		if _, err := v.Resolve(ctx, name); errCode(err) != httpx.CodeNotFound {
			t.Errorf("Resolve(%q) = %v, want NOT_FOUND", name, err)
		}
	}
	// Rejection never reaches the database.
	if n, want := cov2RowCount(t, v), len(valid); n != want {
		t.Fatalf("stored rows = %d, want %d (only the accepted names)", n, want)
	}
}

func TestSetMapsInsertFailureToConflict(t *testing.T) {
	v, _ := openTestVault(t)
	ctx := context.Background()
	if _, err := v.Set(ctx, "first", []byte("fake-first-value")); err != nil {
		t.Fatal(err)
	}
	if _, err := v.db.Exec(`CREATE TRIGGER cov2_block_insert BEFORE INSERT ON secrets
		BEGIN SELECT RAISE(ABORT, 'cov2 insert blocked'); END`); err != nil {
		t.Fatal(err)
	}
	_, err := v.Set(ctx, "blocked", []byte("fake-blocked-value"))
	if errCode(err) != httpx.CodeConflict {
		t.Fatalf("Set with a blocked insert = %v, want CONFLICT", err)
	}
	if !strings.Contains(err.Error(), `"blocked"`) {
		t.Fatalf("error = %v, want it to name the secret", err)
	}
	if _, err := v.Resolve(ctx, "blocked"); errCode(err) != httpx.CodeNotFound {
		t.Fatalf("blocked secret resolvable: %v", err)
	}
	if _, err := v.db.Exec(`DROP TRIGGER cov2_block_insert`); err != nil {
		t.Fatal(err)
	}
	if got, err := v.Set(ctx, "first", []byte("fake-second-value")); err != nil || got != 2 {
		t.Fatalf("Set after the trigger = (%d, %v), want (2, nil)", got, err)
	}
}

func TestRevokeMapsUpdateFailure(t *testing.T) {
	v, _ := openTestVault(t)
	ctx := context.Background()
	if _, err := v.Set(ctx, "revoke.me", []byte("fake-revoke-value")); err != nil {
		t.Fatal(err)
	}
	if _, err := v.db.Exec(`CREATE TRIGGER cov2_block_update BEFORE UPDATE ON secrets
		BEGIN SELECT RAISE(ABORT, 'cov2 update blocked'); END`); err != nil {
		t.Fatal(err)
	}
	err := v.Revoke(ctx, "revoke.me")
	if err == nil {
		t.Fatal("Revoke with a blocked update succeeded")
	}
	// RR35-008: the driver's cause stays in the chain (so the log says which write failed and why)
	// and httpx still renders the failure as a non-leaking 500 INTERNAL.
	if !strings.Contains(err.Error(), "vault: revoke") || !strings.Contains(err.Error(), "cov2 update blocked") {
		t.Fatalf("Revoke error = %v, want the op and the trigger's cause", err)
	}
	rec := httptest.NewRecorder()
	httpx.WriteError(rec, httptest.NewRequest(http.MethodPost, "/admin/secrets/revoke.me", nil), err)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500 for %v", rec.Code, err)
	}
	if body := rec.Body.String(); strings.Contains(body, "cov2 update blocked") {
		t.Fatalf("driver detail echoed to the client: %s", body)
	}
	// The secret stays active: a failed revoke must not hide data.
	if got := string(mustResolve(t, v, "revoke.me")); got != "fake-revoke-value" {
		t.Fatalf("Resolve after a failed revoke = %q", got)
	}
	if _, err := v.db.Exec(`DROP TRIGGER cov2_block_update`); err != nil {
		t.Fatal(err)
	}
	if err := v.Revoke(ctx, "revoke.me"); err != nil {
		t.Fatalf("Revoke after the trigger: %v", err)
	}
	if _, err := v.Resolve(ctx, "revoke.me"); errCode(err) != httpx.CodeNotFound {
		t.Fatalf("Resolve after revoke = %v, want NOT_FOUND", err)
	}
}

// TestDBFailuresAreInternalProblems covers the read-failure branch of every DB-facing entry point:
// each returns an INTERNAL problem instead of leaking driver text or panicking.
func TestDBFailuresAreInternalProblems(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name string
		call func(*testing.T, *Vault) error
	}{
		{"set", func(t *testing.T, v *Vault) error { _, err := v.Set(ctx, "gone", []byte("v")); return err }},
		{"list", func(t *testing.T, v *Vault) error { _, err := v.List(ctx); return err }},
		{"resolve", func(t *testing.T, v *Vault) error { _, err := v.Resolve(ctx, "gone"); return err }},
		{"rotate", func(t *testing.T, v *Vault) error { return v.Rotate(ctx) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v, _ := openTestVault(t)
			if _, err := v.db.Exec(`DROP TABLE secrets`); err != nil {
				t.Fatal(err)
			}
			err := tc.call(t, v)
			if errCode(err) != httpx.CodeInternal {
				t.Fatalf("%s with a missing table = %v, want INTERNAL", tc.name, err)
			}
			if !strings.Contains(err.Error(), "vault:") {
				t.Fatalf("%s error = %v, want the vault-prefixed diagnosis", tc.name, err)
			}
		})
	}
	t.Run("open", func(t *testing.T) {
		db := testutil.DB(t)
		if _, err := db.Exec(`DROP TABLE secrets`); err != nil {
			t.Fatal(err)
		}
		if _, err := Open(db, t.TempDir(), testutil.NewClock().Now); err == nil {
			t.Fatal("Open succeeded although it cannot inspect stored key versions")
		}
	})
}

func TestListRejectsCorruptTimestamp(t *testing.T) {
	v, _ := openTestVault(t)
	ctx := context.Background()
	for _, name := range []string{"good.one", "bad.two"} {
		if _, err := v.Set(ctx, name, []byte("fake-value-"+name)); err != nil {
			t.Fatal(err)
		}
	}
	items, err := v.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 {
		t.Fatalf("List = %+v, want both secrets", items)
	}
	if want := testutil.NewClock().Now().UTC(); !items[0].CreatedAt.Equal(want) {
		t.Fatalf("CreatedAt = %v, want the clock time %v", items[0].CreatedAt, want)
	}

	if _, err := v.db.Exec(`UPDATE secrets SET created_at = 'yesterday' WHERE name = 'bad.two'`); err != nil {
		t.Fatal(err)
	}
	items, err = v.List(ctx)
	if errCode(err) != httpx.CodeInternal {
		t.Fatalf("List with a corrupt timestamp = %v, want INTERNAL", err)
	}
	if !strings.Contains(err.Error(), "corrupt timestamp") || !strings.Contains(err.Error(), "bad.two") {
		t.Fatalf("error = %v, want it to name the affected secret", err)
	}
	if items != nil {
		t.Fatalf("List returned %+v alongside an error", items)
	}
}

func TestListReportsLatestNonRevokedVersionOnly(t *testing.T) {
	v, _ := openTestVault(t)
	ctx := context.Background()
	clk := testutil.NewClock()
	if _, err := v.Set(ctx, "old.first", []byte("fake-old")); err != nil {
		t.Fatal(err)
	}
	clk.Advance(time.Hour)
	if _, err := v.Set(ctx, "old.first", []byte("fake-newer")); err != nil {
		t.Fatal(err)
	}
	if _, err := v.Set(ctx, "other", []byte("fake-other")); err != nil {
		t.Fatal(err)
	}
	// Hide only the newest version of old.first, the way a partial restore or an operator-directed
	// rollback can leave the table.
	if _, err := v.db.Exec(`UPDATE secrets SET revoked_at = ? WHERE name = 'old.first' AND version = 2`,
		clk.Now().UTC().Format(dbTimeLayout)); err != nil {
		t.Fatal(err)
	}
	items, err := v.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 {
		t.Fatalf("List = %+v, want two entries", items)
	}
	if items[0].Name != "old.first" || items[0].Version != 1 {
		t.Fatalf("first item = %+v, want old.first v1 (the newest live version)", items[0])
	}
	if items[1].Name != "other" || items[1].Version != 1 {
		t.Fatalf("second item = %+v", items[1])
	}
	for _, it := range items {
		if it.Revoked {
			t.Fatalf("live item %+v marked revoked", it)
		}
	}
	if got := string(mustResolve(t, v, "old.first")); got != "fake-old" {
		t.Fatalf("Resolve = %q, want the live v1 value", got)
	}

	if _, err := v.db.Exec(`UPDATE secrets SET revoked_at = ?`, clk.Now().UTC().Format(dbTimeLayout)); err != nil {
		t.Fatal(err)
	}
	items, err = v.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 0 {
		t.Fatalf("List after revoking everything = %+v, want an empty slice", items)
	}
	if items == nil {
		t.Fatal("List returned nil, want an empty slice so the API renders [] rather than null")
	}
}

func TestRotateAbortsWhenRowKeyVersionIsGone(t *testing.T) {
	v, dir := openTestVault(t)
	ctx := context.Background()
	if _, err := v.Set(ctx, "lost", []byte("fake-lost-value")); err != nil {
		t.Fatal(err)
	}
	before := cov2Ciphertext(t, v, "lost", 1)
	if _, err := v.db.Exec(`UPDATE secrets SET key_version = 9 WHERE name = 'lost'`); err != nil {
		t.Fatal(err)
	}
	assertMissingKey(t, v.Rotate(ctx), 9, filepath.Join(dir, "keys", "master.v9.key"))
	// The rotation refused rather than re-encrypting what it could not read.
	if got := cov2Ciphertext(t, v, "lost", 1); !bytes.Equal(got, before) {
		t.Fatal("a row whose key is missing was rewritten during an aborted rotation")
	}
	if vers := cov2KeyVersions(t, v); len(vers) != 1 || vers[0] != 9 {
		t.Fatalf("key_version = %v, want the row untouched at 9", vers)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "keys", "VERSION")); err != nil || string(b) != "1\n" {
		t.Fatalf("VERSION = %q err=%v, want the marker left at 1", b, err)
	}
}

func TestRotateIsIdempotentWhenRowsAlreadyUseTheNewKey(t *testing.T) {
	v, dir := openTestVault(t)
	ctx := context.Background()
	if _, err := v.Set(ctx, "keep", []byte("fake-keep-value")); err != nil {
		t.Fatal(err)
	}
	if err := v.Rotate(ctx); err != nil {
		t.Fatal(err)
	}
	before := cov2Ciphertext(t, v, "keep", 1)

	// Simulate a live process whose active version fell behind a committed rotation (the marker
	// write was lost): the next rotation must be a no-op that catches the marker up.
	if err := v.keys.writeVersion(1); err != nil {
		t.Fatal(err)
	}
	v.keys.active = 1
	if err := v.Rotate(ctx); err != nil {
		t.Fatalf("Rotate with every row already under the new key: %v", err)
	}
	if got := cov2Ciphertext(t, v, "keep", 1); !bytes.Equal(got, before) {
		t.Fatal("rows were re-sealed although they already used the new key version")
	}
	if vers := cov2KeyVersions(t, v); len(vers) != 1 || vers[0] != 2 {
		t.Fatalf("key_version = %v, want [2]", vers)
	}
	if v.keys.active != 2 {
		t.Fatalf("active key version = %d, want 2", v.keys.active)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "keys", "VERSION")); err != nil || string(b) != "2\n" {
		t.Fatalf("VERSION = %q err=%v, want \"2\\n\"", b, err)
	}
	if got := string(mustResolve(t, v, "keep")); got != "fake-keep-value" {
		t.Fatalf("Resolve = %q", got)
	}
}

func TestOpenCompletesLostVersionMarker(t *testing.T) {
	v, dir := openTestVault(t)
	ctx := context.Background()
	if _, err := v.Set(ctx, "marker", []byte("fake-marker-value")); err != nil {
		t.Fatal(err)
	}
	if err := v.Rotate(ctx); err != nil {
		t.Fatal(err)
	}
	// Committed rotation, lost marker: startup must adopt key 2 instead of staying on key 1.
	if err := v.keys.writeVersion(1); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(v.db, dir, testutil.NewClock().Now)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if reopened.keys.active != 2 {
		t.Fatalf("active = %d, want 2", reopened.keys.active)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "keys", "VERSION")); err != nil || string(b) != "2\n" {
		t.Fatalf("VERSION = %q err=%v, want \"2\\n\"", b, err)
	}
	if got := string(mustResolve(t, reopened, "marker")); got != "fake-marker-value" {
		t.Fatalf("Resolve = %q", got)
	}
}

func TestOpenFailsWhenCommittedKeyFileIsGone(t *testing.T) {
	v, dir := openTestVault(t)
	ctx := context.Background()
	if _, err := v.Set(ctx, "gone", []byte("fake-gone-value")); err != nil {
		t.Fatal(err)
	}
	if err := v.Rotate(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := v.db.Exec(`UPDATE secrets SET key_version = 3 WHERE name = 'gone'`); err != nil {
		t.Fatal(err)
	}
	if err := v.keys.writeVersion(1); err != nil {
		t.Fatal(err)
	}
	_, err := Open(v.db, dir, testutil.NewClock().Now)
	assertMissingKey(t, err, 3, filepath.Join(dir, "keys", "master.v3.key"))
	if b, err := os.ReadFile(filepath.Join(dir, "keys", "VERSION")); err != nil || string(b) != "1\n" {
		t.Fatalf("VERSION = %q err=%v, want the marker untouched after a failed recovery", b, err)
	}
}

func TestOpenFailsWhenVersionMarkerCannotBeRecovered(t *testing.T) {
	requireUnixPerms(t)
	v, dir := openTestVault(t)
	ctx := context.Background()
	if _, err := v.Set(ctx, "locked", []byte("fake-locked-value")); err != nil {
		t.Fatal(err)
	}
	if err := v.Rotate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := v.keys.writeVersion(1); err != nil {
		t.Fatal(err)
	}
	// Block the marker write with a directory sitting on the atomic-write temp file (a read-only
	// directory is not an option: newKeyRing chmods the keys directory back to 0700 on every open).
	keys := filepath.Join(dir, "keys")
	blockedTmp := filepath.Join(keys, "VERSION.tmp")
	if err := os.Mkdir(blockedTmp, 0o700); err != nil {
		t.Fatal(err)
	}

	if _, err := Open(v.db, dir, testutil.NewClock().Now); err == nil {
		t.Fatal("Open recovered a rotation it could not record durably")
	}
	if b, err := os.ReadFile(filepath.Join(keys, "VERSION")); err != nil || string(b) != "1\n" {
		t.Fatalf("VERSION = %q err=%v, want the marker left at 1", b, err)
	}
	if err := os.Remove(blockedTmp); err != nil {
		t.Fatal(err)
	}
	recovered, err := Open(v.db, dir, testutil.NewClock().Now)
	if err != nil {
		t.Fatalf("Open after the directory became writable: %v", err)
	}
	if got := string(mustResolve(t, recovered, "locked")); got != "fake-locked-value" {
		t.Fatalf("Resolve = %q", got)
	}
}

func TestNewIDIsUUIDv7(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 8; i++ {
		id, err := newID()
		if err != nil {
			t.Fatalf("newID: %v", err)
		}
		if len(id) != 36 || id[8] != '-' || id[13] != '-' || id[18] != '-' || id[23] != '-' {
			t.Fatalf("newID = %q, want canonical 8-4-4-4-12 form", id)
		}
		// Version 7 (unix-ms) and the RFC 4122 variant nibble, so ids sort by creation time.
		if id[14] != '7' {
			t.Fatalf("newID = %q, want a version-7 UUID", id)
		}
		if !strings.ContainsRune("89ab", rune(id[19])) {
			t.Fatalf("newID = %q, want variant nibble in [89ab]", id)
		}
		if seen[id] {
			t.Fatalf("duplicate id %q", id)
		}
		seen[id] = true
	}
}

// TestListAndRotateRejectRowsWithUnreadableColumns pins that a hand-damaged row (SQLite has no
// runtime type enforcement) fails closed as an INTERNAL problem instead of being read as version 0.
func TestListAndRotateRejectRowsWithUnreadableColumns(t *testing.T) {
	v, _ := openTestVault(t)
	ctx := context.Background()
	if _, err := v.Set(ctx, "good", []byte("fake-good-value")); err != nil {
		t.Fatal(err)
	}
	if _, err := v.db.Exec(`INSERT INTO secrets (id, name, version, ciphertext, key_version, created_at, revoked_at)
		VALUES ('fake-id-damaged', 'damaged', 'not-a-number', CAST('x' AS BLOB), 1, '2026-01-02T03:04:05Z', NULL)`); err != nil {
		t.Fatal(err)
	}
	if _, err := v.List(ctx); errCode(err) != httpx.CodeInternal || !strings.Contains(err.Error(), "list failed") {
		t.Fatalf("List over a damaged row = %v, want INTERNAL list failure", err)
	}
	err := v.Rotate(ctx)
	if errCode(err) != httpx.CodeInternal || !strings.Contains(err.Error(), "rotation read failed") {
		t.Fatalf("Rotate over a damaged row = %v, want INTERNAL rotation failure", err)
	}
	// The rotation aborted before the write transaction: the healthy row is untouched.
	if got := string(mustResolve(t, v, "good")); got != "fake-good-value" {
		t.Fatalf("Resolve after the aborted rotation = %q", got)
	}
	if vers := cov2KeyVersions(t, v); len(vers) != 2 || vers[0] != 1 || vers[1] != 1 {
		t.Fatalf("key_version = %v, want both rows still at 1", vers)
	}
}

func TestRotateRollsBackWhenTheUpdateFails(t *testing.T) {
	v, dir := openTestVault(t)
	ctx := context.Background()
	if _, err := v.Set(ctx, "one", []byte("fake-one-value")); err != nil {
		t.Fatal(err)
	}
	if _, err := v.Set(ctx, "two", []byte("fake-two-value")); err != nil {
		t.Fatal(err)
	}
	before := map[string][]byte{"one": cov2Ciphertext(t, v, "one", 1), "two": cov2Ciphertext(t, v, "two", 1)}
	if _, err := v.db.Exec(`CREATE TRIGGER cov3_block_update BEFORE UPDATE ON secrets
		BEGIN SELECT RAISE(ABORT, 'cov3 update blocked'); END`); err != nil {
		t.Fatal(err)
	}
	err := v.Rotate(ctx)
	if errCode(err) != httpx.CodeInternal {
		t.Fatalf("Rotate with a blocked update = %v, want INTERNAL", err)
	}
	if !strings.Contains(err.Error(), "rotation update failed") {
		t.Fatalf("error = %v, want the rotation-update diagnosis", err)
	}
	// Everything rolled back together: no half-rotated table, and every secret still resolves.
	for name, blob := range before {
		if got := cov2Ciphertext(t, v, name, 1); !bytes.Equal(got, blob) {
			t.Fatalf("%s ciphertext changed although the rotation failed", name)
		}
	}
	if vers := cov2KeyVersions(t, v); len(vers) != 2 || vers[0] != 1 || vers[1] != 1 {
		t.Fatalf("key_version = %v, want every row still at 1 after the rollback", vers)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "keys", "VERSION")); err != nil || string(b) != "1\n" {
		t.Fatalf("VERSION = %q err=%v, want the marker left at 1", b, err)
	}
	if _, err := v.Resolve(ctx, "one"); err != nil {
		t.Fatalf("Resolve after the failed rotation: %v", err)
	}

	// Retrying is safe: the key file created by the failed attempt is reused, not overwritten.
	if _, err := v.db.Exec(`DROP TRIGGER cov3_block_update`); err != nil {
		t.Fatal(err)
	}
	if err := v.Rotate(ctx); err != nil {
		t.Fatalf("Rotate retry: %v", err)
	}
	if vers := cov2KeyVersions(t, v); len(vers) != 2 || vers[0] != 2 || vers[1] != 2 {
		t.Fatalf("key_version = %v, want both rows at 2", vers)
	}
	for name, want := range map[string]string{"one": "fake-one-value", "two": "fake-two-value"} {
		if got := string(mustResolve(t, v, name)); got != want {
			t.Fatalf("%s = %q, want %q", name, got, want)
		}
	}
}

func TestRotateKeepsCommittedRowsWhenTheMarkerWriteFails(t *testing.T) {
	v, dir := openTestVault(t)
	ctx := context.Background()
	if _, err := v.Set(ctx, "committed", []byte("fake-committed-value")); err != nil {
		t.Fatal(err)
	}
	// Fail the post-commit VERSION marker write, the interruption window Open is built to repair.
	blockedTmp := filepath.Join(dir, "keys", "VERSION.tmp")
	if err := os.Mkdir(blockedTmp, 0o700); err != nil {
		t.Fatal(err)
	}
	err := v.Rotate(ctx)
	if err == nil || !strings.Contains(err.Error(), "VERSION") {
		t.Fatalf("Rotate = %v, want the marker-write failure", err)
	}
	var problem *httpx.Problem
	if errors.As(err, &problem) {
		t.Fatalf("Rotate error = %v, want the raw filesystem failure rather than a Problem", err)
	}
	if vers := cov2KeyVersions(t, v); len(vers) != 1 || vers[0] != 2 {
		t.Fatalf("key_version = %v, want the committed rows at 2", vers)
	}
	if b, rerr := os.ReadFile(filepath.Join(dir, "keys", "VERSION")); rerr != nil || string(b) != "1\n" {
		t.Fatalf("VERSION = %q err=%v, want the marker left at 1", b, rerr)
	}
	if got := string(mustResolve(t, v, "committed")); got != "fake-committed-value" {
		t.Fatalf("in-process Resolve after the failed marker write = %q", got)
	}

	if err := os.Remove(blockedTmp); err != nil {
		t.Fatal(err)
	}
	recovered, err := Open(v.db, dir, testutil.NewClock().Now)
	if err != nil {
		t.Fatalf("Open after the interruption: %v", err)
	}
	if recovered.keys.active != 2 {
		t.Fatalf("active = %d, want startup to adopt the committed key version 2", recovered.keys.active)
	}
	if got := string(mustResolve(t, recovered, "committed")); got != "fake-committed-value" {
		t.Fatalf("Resolve after recovery = %q", got)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "keys", "VERSION")); err != nil || string(b) != "2\n" {
		t.Fatalf("VERSION = %q err=%v, want \"2\\n\" after recovery", b, err)
	}
}
