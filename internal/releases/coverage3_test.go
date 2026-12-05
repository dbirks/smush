package releases

// coverage3_test.go covers the signing-key failure surface (A-03): the key and
// rotation files are the trust anchor of the whole deployment pipeline, so every
// way they can be missing, unreadable, corrupt or refused by the database has to
// answer with an typed error instead of half-a-key. Failures are provoked with
// real file permissions, real triggers and a real read-only directory.

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/testutil"
)

// cov2CanWrite checks whether the permission-denied tricks below can be expected
// to work: root ignores the mode bits entirely.
func cov2CanWrite(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permission bits are not a thing here")
	}
	if os.Geteuid() == 0 {
		t.Skip("running as root: mode bits are not enforced")
	}
}

func TestCov3SignerWithoutAKeyChain(t *testing.T) {
	ctx := context.Background()
	db := newDB(t)
	s := NewSigner(db, t.TempDir()+"/keys", testutil.NewClock().Now)

	// No key at all: Sign and ActiveKeyID refuse rather than signing with nothing.
	if _, _, err := s.Sign(ctx, []byte("{}")); problemCode(err) != httpx.CodeInternal {
		t.Errorf("Sign with no key = %v, want INTERNAL", err)
	} else if !strings.Contains(err.Error(), "EnsureKey") {
		t.Errorf("Sign with no key = %v, want the EnsureKey hint", err)
	}
	if _, err := s.ActiveKeyID(ctx); problemCode(err) != httpx.CodeInternal {
		t.Errorf("ActiveKeyID with no key = %v, want INTERNAL", err)
	}
	// Rotation needs something to rotate away from (A-03: no silent trust switch).
	if _, _, err := s.Rotate(ctx); problemCode(err) != httpx.CodeConflict {
		t.Errorf("Rotate with no key = %v, want CONFLICT", err)
	}
	// A key row that points at no file is corrupt state, not an absent key.
	if _, err := db.Exec(`INSERT INTO signing_keys (key_id, public_key, private_ref, status, created_at)
		VALUES ('cov3-missing','AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=','keys/cov3-missing.ed25519',
		        'active','2026-01-02T03:04:05Z')`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ActiveKeyID(ctx); err == nil || !strings.Contains(err.Error(), "key file missing") {
		t.Errorf("ActiveKeyID with a missing key file = %v, want \"key file missing\"", err)
	}
	if _, err := s.activeByID(ctx, "cov3-no-such-key"); problemCode(err) != httpx.CodeNotFound {
		t.Errorf("activeByID for an unknown id = %v, want NOT_FOUND", err)
	}

	// The chain table is unreadable: every reader answers INTERNAL, and the error
	// never carries the driver text to the client.
	if _, err := db.Exec(`DROP TABLE signing_keys`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		call func() error
	}{
		{"Sign", func() error { _, _, err := s.Sign(ctx, []byte("{}")); return err }},
		{"ActiveKeyID", func() error { _, err := s.ActiveKeyID(ctx); return err }},
		{"TrustRoot", func() error { _, err := s.TrustRoot(ctx); return err }},
		{"RotationStatements", func() error { _, err := s.RotationStatements(ctx); return err }},
		{"Rotate", func() error { _, _, err := s.Rotate(ctx); return err }},
	} {
		if err := tc.call(); problemCode(err) != httpx.CodeInternal {
			t.Errorf("%s with no signing_keys table = %v, want INTERNAL", tc.name, err)
		}
	}
}

func TestCov3RotationChainReadsTheFiles(t *testing.T) {
	ctx := context.Background()
	db := newDB(t)
	clk := testutil.NewClock()
	keys := t.TempDir() + "/keys"
	s := NewSigner(db, keys, clk.Now)
	if _, _, err := s.EnsureKey(ctx); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Rotate(ctx); err != nil {
		t.Fatal(err)
	}
	chain, err := s.TrustRoot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(chain) != 2 {
		t.Fatalf("trust root = %d keys, want 2", len(chain))
	}
	stmts, err := s.RotationStatements(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(stmts) != 1 {
		t.Fatalf("rotation statements = %d, want 1", len(stmts))
	}
	rotDir := filepath.Join(keys, "rotations")

	// The statement file is gone: the chain cannot be authorised, so sync refuses
	// to publish a trust root it cannot prove (A-03).
	entries, err := os.ReadDir(rotDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("rotation files = %d, want 1", len(entries))
	}
	path := filepath.Join(rotDir, entries[0].Name())
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RotationStatements(ctx); err == nil ||
		!strings.Contains(err.Error(), "rotation statement") {
		t.Errorf("RotationStatements with a deleted statement file = %v, want the rotation context", err)
	}
	// It exists but is not a statement.
	if err := os.WriteFile(path, []byte("{ not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RotationStatements(ctx); err == nil || !strings.Contains(err.Error(), "corrupt") {
		t.Errorf("RotationStatements with a corrupt file = %v, want \"corrupt\"", err)
	}
	// It parses but carries nothing.
	if err := os.WriteFile(path, []byte(`{"statement":{},"signature":""}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RotationStatements(ctx); err == nil || !strings.Contains(err.Error(), "corrupt") {
		t.Errorf("RotationStatements with an empty signature = %v, want \"corrupt\"", err)
	}
}

func TestCov3RotationStatementJSONKeepsTheLegacyShape(t *testing.T) {
	// The current wire form: the statement is a JSON string.
	var cur RotationStatement
	if err := json.Unmarshal([]byte(`{"statement":"{\"type\":\"x\"}","signature":"sig"}`), &cur); err != nil {
		t.Fatalf("current form: %v", err)
	}
	if string(cur.Statement) != `{"type":"x"}` || cur.Signature != "sig" {
		t.Errorf("current form decoded as %+v", cur)
	}
	// The legacy form: the statement was embedded as a JSON value.
	var legacy RotationStatement
	if err := json.Unmarshal([]byte(`{"statement":{"type":"x"},"signature":"sig"}`), &legacy); err != nil {
		t.Fatalf("legacy form: %v", err)
	}
	if string(legacy.Statement) != `{"type":"x"}` || legacy.Signature != "sig" {
		t.Errorf("legacy form decoded as %+v", legacy)
	}
	// Round-tripping always writes the current form.
	out, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), `"statement":"{`) {
		t.Errorf("Marshal(RotationStatement) = %s, want the statement as a string", out)
	}
	// Garbage is refused.
	if err := json.Unmarshal([]byte(`[1,2]`), &cur); err == nil {
		t.Error("Unmarshal(array) = nil, want an error")
	}
}

func TestCov3KeyDirFailures(t *testing.T) {
	cov2CanWrite(t)
	ctx := context.Background()
	db := newDB(t)
	clk := testutil.NewClock()

	// The parent of the keys directory is a regular file: the directory can never
	// be created, so no key can exist (G-03: keys are backed up separately, and a
	// server that cannot create them must not start signing).
	blocker := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	blocked := NewSigner(db, filepath.Join(blocker, "keys"), clk.Now)
	if _, _, err := blocked.EnsureKey(ctx); err == nil ||
		!strings.Contains(err.Error(), "keys dir") {
		t.Errorf("EnsureKey with an uncreatable keys dir = %v, want \"keys dir\"", err)
	}
	if _, err := db.Exec(`SELECT count(*) FROM signing_keys`); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM signing_keys`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("signing_keys rows after the failed EnsureKey = %d, want 0", n)
	}

	// The keys directory exists but cannot be written: the key file write fails and
	// no row is committed.
	roKeys := filepath.Join(t.TempDir(), "keys")
	if err := os.MkdirAll(filepath.Join(roKeys, "rotations"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(roKeys, "rotations", "cov3"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(roKeys, "rotations"), 0o500); err != nil {
		t.Fatal(err)
	}
	s := NewSigner(db, roKeys, clk.Now)
	if _, _, err := s.EnsureKey(ctx); err != nil {
		t.Fatalf("EnsureKey (the keys dir itself is writable): %v", err)
	}
	// Rotation now has to write a statement file it cannot write (A-03).
	if _, _, err := s.Rotate(ctx); err == nil || !strings.Contains(err.Error(), "rotation statement") {
		t.Errorf("Rotate with an unwritable rotations dir = %v, want \"rotation statement\"", err)
	}
	var active int
	if err := db.QueryRow(`SELECT count(*) FROM signing_keys WHERE status = 'active'`).Scan(&active); err != nil {
		t.Fatal(err)
	}
	if active != 1 {
		t.Errorf("active keys after the failed rotate = %d, want the original 1", active)
	}
	if err := os.Chmod(filepath.Join(roKeys, "rotations"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Rotate(ctx); err != nil {
		t.Errorf("Rotate after fixing the directory: %v", err)
	}

	// The keys directory itself is read-only: the key file cannot be created. This
	// needs a database of its own, because the shared one already has an active key
	// whose file lives under a different directory.
	roDB := newDB(t)
	ro2 := filepath.Join(t.TempDir(), "keys")
	if err := os.Mkdir(ro2, 0o500); err != nil {
		t.Fatal(err)
	}
	if _, _, err := NewSigner(roDB, ro2, clk.Now).EnsureKey(ctx); err == nil ||
		!strings.Contains(err.Error(), "signing key file") {
		t.Errorf("EnsureKey with a read-only keys dir = %v, want \"signing key file\"", err)
	}
	var keyRows int
	if err := roDB.QueryRow(`SELECT count(*) FROM signing_keys`).Scan(&keyRows); err != nil {
		t.Fatal(err)
	}
	if keyRows != 0 {
		t.Errorf("signing_keys rows after the read-only-dir failure = %d, want 0", keyRows)
	}
}

func TestCov3SigningDatabaseRefusesTheWrite(t *testing.T) {
	ctx := context.Background()
	db := newDB(t)
	s := NewSigner(db, t.TempDir()+"/keys", testutil.NewClock().Now)
	if _, _, err := s.EnsureKey(ctx); err != nil {
		t.Fatal(err)
	}

	// The retirement of the old key is refused outright.
	if _, err := db.Exec(`CREATE TRIGGER cov3_no_retire BEFORE UPDATE ON signing_keys
		BEGIN SELECT RAISE(ABORT, 'cov3: retire blocked'); END`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Rotate(ctx); problemCode(err) != httpx.CodeInternal {
		t.Errorf("Rotate with a blocked retire = %v, want INTERNAL", err)
	} else if !strings.Contains(err.Error(), "signing keys") {
		t.Errorf("blocked retire error = %v, want the signing-keys context", err)
	}
	if _, err := db.Exec(`DROP TRIGGER cov3_no_retire`); err != nil {
		t.Fatal(err)
	}

	// The retirement is silently dropped: the new key must not be activated without
	// it, or two keys would be active at once (A-03).
	if _, err := db.Exec(`CREATE TRIGGER cov3_steal_retire BEFORE UPDATE ON signing_keys
		BEGIN SELECT RAISE(IGNORE); END`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Rotate(ctx); err == nil ||
		!strings.Contains(err.Error(), "no longer active") {
		t.Errorf("Rotate with a swallowed retire = %v, want \"no longer active\"", err)
	}
	if _, err := db.Exec(`DROP TRIGGER cov3_steal_retire`); err != nil {
		t.Fatal(err)
	}

	// The activation insert is refused.
	if _, err := db.Exec(`CREATE TRIGGER cov3_no_key_insert BEFORE INSERT ON signing_keys
		BEGIN SELECT RAISE(ABORT, 'cov3: insert blocked'); END`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Rotate(ctx); problemCode(err) != httpx.CodeInternal {
		t.Errorf("Rotate with a blocked insert = %v, want INTERNAL", err)
	}
	if _, err := db.Exec(`DROP TRIGGER cov3_no_key_insert`); err != nil {
		t.Fatal(err)
	}
	// Only the original key is active: every failed rotation left nothing behind.
	var active []string
	rows, err := db.Query(`SELECT key_id FROM signing_keys WHERE status = 'active'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		active = append(active, id)
	}
	if len(active) != 1 {
		t.Errorf("active keys after the failed rotations = %v, want exactly one", active)
	}
	if _, _, err := s.Rotate(ctx); err != nil {
		t.Errorf("Rotate after clearing the triggers: %v", err)
	}

	// A transaction that cannot start at all.
	closed := newDB(t)
	if err := closed.Close(); err != nil {
		t.Fatal(err)
	}
	dead := NewSigner(closed, t.TempDir()+"/keys", testutil.NewClock().Now)
	if _, _, err := dead.EnsureKey(ctx); err == nil {
		t.Error("EnsureKey on a closed pool = nil, want an error")
	}
	if _, _, err := dead.Rotate(ctx); err == nil {
		t.Error("Rotate on a closed pool = nil, want an error")
	}
	// A cancelled context is not retried into a key.
	// A context that dies mid-key is an error, not a half-created key: the insert is
	// inside the transaction, so nothing is committed.
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, _, err := NewSigner(db, t.TempDir()+"/keys", func() time.Time {
		return time.Unix(0, 0).UTC()
	}).EnsureKey(cctx); err == nil {
		t.Error("EnsureKey(cancelled context) = nil, want an error")
	}
	var activeRows int
	if err := db.QueryRow(`SELECT count(*) FROM signing_keys WHERE status = 'active'`).Scan(&activeRows); err != nil {
		t.Fatal(err)
	}
	if activeRows != 1 {
		t.Errorf("active keys after the cancelled attempt = %d, want the single original", activeRows)
	}
}

func TestCov3WriteDurableFileFailures(t *testing.T) {
	cov2CanWrite(t)
	dir := t.TempDir()
	data := []byte("cov3 payload")

	// The directory cannot be created: its parent is a file.
	blocker := filepath.Join(dir, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := writeDurableFile(filepath.Join(blocker, "sub"), "k", data); err == nil {
		t.Error("writeDurableFile under a file = nil, want the mkdir failure")
	}

	// The file already exists: O_EXCL is deliberate, a key is never overwritten.
	good := filepath.Join(dir, "keys")
	cov2WriteDurableIntoFile(t, good, "k", data)
	if err := writeDurableFile(good, "k", data); err == nil {
		t.Error("writeDurableFile over an existing key = nil, want the exclusive-create failure")
	}
	fi, err := os.Stat(filepath.Join(good, "k"))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("key file mode = %o, want 600", fi.Mode().Perm())
	}

	// The directory cannot be re-opened for the fsync that proves the rename-less
	// write is on disk: the write itself succeeded, so the file stays and the
	// caller is told the durability step failed.
	noRead := filepath.Join(dir, "no-read")
	if err := os.MkdirAll(filepath.Join(noRead, "inner"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(noRead, "inner"), 0o300); err != nil {
		t.Fatal(err)
	}
	if err := writeDurableFile(filepath.Join(noRead, "inner"), "k2", data); err == nil {
		t.Error("writeDurableFile into a directory that cannot be read = nil, want the sync failure")
	}
	// The parent directory cannot be opened either.
	if err := os.Chmod(noRead, 0o300); err != nil {
		t.Fatal(err)
	}
	if err := writeDurableFile(filepath.Join(noRead, "inner"), "k3", data); err == nil {
		t.Error("writeDurableFile under an unreadable parent = nil, want a failure")
	}
	if err := os.Chmod(noRead, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(noRead, "inner"), 0o700); err != nil {
		t.Fatal(err)
	}
}

func TestCov3VerifyRefusesASemanticallyInvalidManifestItCannotDeny(t *testing.T) {
	ctx := context.Background()
	db := newDB(t)
	s := NewSigner(db, t.TempDir()+"/keys", testutil.NewClock().Now)
	if _, _, err := s.EnsureKey(ctx); err != nil {
		t.Fatal(err)
	}
	// Two assets with the same path: the bytes are canonical and the signature is
	// real, so only the semantic pass can catch it (B-03).
	m := testManifest(testAppUUID(), 1)
	m.Assets = []Asset{
		{Path: "a.png", Hash: fakeHash("one"), Bytes: 1},
		{Path: "a.png", Hash: fakeHash("two"), Bytes: 2},
	}
	canonical := mustCanonical(t, m)
	sig, keyID, err := s.Sign(ctx, canonical)
	if err != nil {
		t.Fatal(err)
	}
	sr := SignedRelease{Manifest: string(canonical), Signature: sig, KeyID: keyID, Alg: Alg}
	_, err = Verify(sr, trustMap(t, s))
	mustCode(t, err, httpx.CodeInvalidArgument)
	if !strings.Contains(err.Error(), "duplicate asset path") {
		t.Errorf("Verify of a duplicate-path manifest = %v, want the duplicate refusal", err)
	}
}

func TestCov3StoreCreateKeepsKeyAndTransactionSeparate(t *testing.T) {
	ctx := context.Background()
	db := newDB(t)
	insertApp(t, db, testAppUUID(), "com.example.cov3store")
	clk := testutil.NewClock()
	keys := t.TempDir() + "/keys"
	s := NewSigner(db, keys, clk.Now)
	st := NewStore(db, s, clk.Now)

	// Key material is created before the generation transaction, so a signing
	// failure never leaves a half-written generation (A-03).
	closed, err := sql.Open("sqlite", "file:"+filepath.Join(t.TempDir(), "gone.db")+"?_pragma=busy_timeout(50)")
	if err != nil {
		t.Fatal(err)
	}
	if err := closed.Close(); err != nil {
		t.Fatal(err)
	}
	deadSigner := NewSigner(closed, keys, clk.Now)
	if _, err := NewStore(db, deadSigner, clk.Now).Create(ctx, testAppUUID(), testManifest(testAppUUID(), 0), "admin"); err == nil {
		t.Error("Create with a signer over a closed pool = nil, want an error")
	}

	// A valid manifest that fails validation inside the transaction is refused
	// before anything is signed or stored.
	m := testManifest(testAppUUID(), 0)
	m.EntryBytes = MaxEntryBytesWatch + 1
	if _, err := st.Create(ctx, testAppUUID(), m, "admin"); problemCode(err) != httpx.CodeInvalidArgument {
		t.Errorf("Create with an oversized entry = %v, want INVALID_ARGUMENT", err)
	}
	var gens int
	if err := db.QueryRow(`SELECT count(*) FROM generations`).Scan(&gens); err != nil {
		t.Fatal(err)
	}
	if gens != 0 {
		t.Errorf("generations after the refused Create = %d, want 0", gens)
	}
	if _, err := st.Create(ctx, testAppUUID(), testManifest(testAppUUID(), 0), "admin"); err != nil {
		t.Fatalf("baseline Create: %v", err)
	}
}
