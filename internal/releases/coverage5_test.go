package releases

// coverage5_test.go holds the generation-store and signing-key failure pins split out
// of coverage2_test.go: the release pipeline's own error-to-Problem mapping when the
// key material, the artifact retention or the generations table itself is unusable
// (A-03, B-03, G-01).

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/testutil"
)

func TestCov2StoreKeyAndTransactionFailures(t *testing.T) {
	db := newDB(t)
	insertApp(t, db, testAppUUID(), "com.example.cov2store")
	ctx := context.Background()

	// No key yet and the key directory cannot be created: Store.Create reports the
	// signer's failure and writes nothing.
	blocker := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	brokenSigner := NewSigner(db, filepath.Join(blocker, "keys"), testutil.NewClock().Now)
	st := NewStore(db, brokenSigner, nil)
	_, err := st.Create(ctx, testAppUUID(), testManifest(testAppUUID(), 0), "admin")
	if err == nil || problemCode(err) != httpx.CodeInternal {
		t.Fatalf("Create with an uncreatable keys dir = %v, want INTERNAL", err)
	}
	if !strings.Contains(err.Error(), "keys dir") {
		t.Errorf("keys dir error = %v", err)
	}

	// A live key whose file is unreadable is an internal failure at signing time,
	// never a partially written generation.
	clk := testutil.NewClock()
	keys := filepath.Join(t.TempDir(), "keys")
	okSigner := NewSigner(db, keys, clk.Now)
	if _, _, err := okSigner.EnsureKey(ctx); err != nil {
		t.Fatal(err)
	}
	good := NewStore(db, okSigner, clk.Now)
	if _, err := good.Create(ctx, testAppUUID(), testManifest(testAppUUID(), 0), "admin"); err != nil {
		t.Fatalf("baseline Create: %v", err)
	}
	var keyID, ref string
	if err := db.QueryRow(`SELECT key_id, private_ref FROM signing_keys WHERE status = 'active'`).
		Scan(&keyID, &ref); err != nil {
		t.Fatal(err)
	}
	keyPath := filepath.Join(filepath.Dir(keys), ref)
	if keyPath != filepath.Join(keys, keyID+KeyFileSuffix) {
		t.Logf("private_ref %q resolved to %s", ref, keyPath)
	}
	keyFileBackup, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatalf("read the key file the signer wrote: %v", err)
	}
	if err := os.Chmod(keyPath, 0o000); err != nil {
		t.Fatal(err)
	}
	if _, err := good.Create(ctx, testAppUUID(), testManifest(testAppUUID(), 0), "admin"); err == nil {
		t.Error("Create with an unreadable key file = nil, want an error")
	}
	if err := os.Chmod(keyPath, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, []byte("garbage\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := good.Create(ctx, testAppUUID(), testManifest(testAppUUID(), 0), "admin"); err == nil ||
		!strings.Contains(err.Error(), "corrupt key file") {
		t.Errorf("Create with a corrupt key file = %v, want \"corrupt key file\"", err)
	}
	if err := os.Chmod(keyPath, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := good.Create(ctx, testAppUUID(), testManifest(testAppUUID(), 0), "admin"); err == nil ||
		!strings.Contains(err.Error(), "readable") {
		t.Errorf("Create with a group-readable key file = %v, want the mode refusal", err)
	}
	// A public_key column that is not this key is corrupt state (A-03).
	if err := os.WriteFile(keyPath, keyFileBackup, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(keyPath, 0o600); err != nil {
		t.Fatal(err)
	}
	other := ed25519.PublicKey(make([]byte, ed25519.PublicKeySize))
	if _, err := db.Exec(`UPDATE signing_keys SET public_key = ?`, base64.StdEncoding.EncodeToString(other)); err != nil {
		t.Fatal(err)
	}
	if _, err := good.Create(ctx, testAppUUID(), testManifest(testAppUUID(), 0), "admin"); err == nil ||
		!strings.Contains(err.Error(), "does not match") {
		t.Errorf("Create with a mismatched public_key column = %v, want the mismatch", err)
	}
	if _, err := db.Exec(`UPDATE signing_keys SET public_key = 'not base64!'`); err != nil {
		t.Fatal(err)
	}
	if _, err := good.Create(ctx, testAppUUID(), testManifest(testAppUUID(), 0), "admin"); err == nil ||
		!strings.Contains(err.Error(), "corrupt public_key column") {
		t.Errorf("Create with an undecodable public_key column = %v, want the corruption", err)
	}
}

func TestCov2StoreDBFailures(t *testing.T) {
	db := newDB(t)
	insertApp(t, db, testAppUUID(), "com.example.cov2dbfail")
	clk := testutil.NewClock()
	signer := NewSigner(db, t.TempDir()+"/keys", clk.Now)
	st := NewStore(db, signer, clk.Now)
	ctx := context.Background()

	// Artifact retention fails: nothing is committed (B-03 refuses a generation
	// pointing at an object the store will not hold).
	st.SetObjects(cov2BadRefs{err: errors.New("cov2: object gone")})
	_, err := st.Create(ctx, testAppUUID(), testManifest(testAppUUID(), 0), "admin")
	mustCode(t, err, httpx.CodeNotFound)
	if !strings.Contains(err.Error(), "generation artifact") {
		t.Errorf("retention failure = %v, want the artifact context", err)
	}
	st.SetObjects(nil)

	// The insert is refused by a trigger.
	if _, err := db.Exec(`CREATE TRIGGER cov2_no_generation BEFORE INSERT ON generations
		BEGIN SELECT RAISE(ABORT, 'cov2: generation insert blocked'); END`); err != nil {
		t.Fatal(err)
	}
	_, err = st.Create(ctx, testAppUUID(), testManifest(testAppUUID(), 0), "admin")
	mustCode(t, err, httpx.CodeInternal)
	if !strings.Contains(err.Error(), "generation insert") {
		t.Errorf("blocked generation insert = %v, want the insert context", err)
	}
	if _, err := db.Exec(`DROP TRIGGER cov2_no_generation`); err != nil {
		t.Fatal(err)
	}

	// The write-lock touch of the apps row is refused: the same INTERNAL answer.
	if _, err := db.Exec(`CREATE TRIGGER cov2_no_apps BEFORE UPDATE ON apps
		BEGIN SELECT RAISE(ABORT, 'cov2: apps touch blocked'); END`); err != nil {
		t.Fatal(err)
	}
	_, err = st.Create(ctx, testAppUUID(), testManifest(testAppUUID(), 0), "admin")
	mustCode(t, err, httpx.CodeInternal)
	if _, err := db.Exec(`DROP TRIGGER cov2_no_apps`); err != nil {
		t.Fatal(err)
	}

	// A baseline generation for the reader tests below.
	if _, err := st.Create(ctx, testAppUUID(), testManifest(testAppUUID(), 0), "admin"); err != nil {
		t.Fatalf("baseline Create: %v", err)
	}
	if err := st.SetPinned(ctx, testAppUUID(), 1, true); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE generations SET pinned = 'not-an-integer'`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"Get", errOf(st.Get(ctx, testAppUUID(), 1))},
		{"Latest", errOf(st.Latest(ctx, testAppUUID()))},
		{"List", errOf(st.List(ctx, testAppUUID()))},
	} {
		if tc.err == nil || !strings.Contains(tc.err.Error(), "Scan") {
			t.Errorf("%s on an unreadable row = %v, want the column scan failure", tc.name, tc.err)
		}
	}

	// The pin update itself can fail.
	if _, err := db.Exec(`UPDATE generations SET pinned = 1`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TRIGGER cov2_no_pin BEFORE UPDATE ON generations
		BEGIN SELECT RAISE(ABORT, 'cov2: pin blocked'); END`); err != nil {
		t.Fatal(err)
	}
	err = st.SetPinned(ctx, testAppUUID(), 1, false)
	mustCode(t, err, httpx.CodeInternal)
	if _, err := db.Exec(`DROP TRIGGER cov2_no_pin`); err != nil {
		t.Fatal(err)
	}

	// The whole table is gone: reads report the internal failure.
	if _, err := db.Exec(`DROP TABLE generations`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.List(ctx, testAppUUID()); problemCode(err) != httpx.CodeInternal {
		t.Errorf("List with no table = %v, want INTERNAL", err)
	}
	// Get and Latest hand the driver error back unchanged: a missing table is not
	// one of the shapes MapError rewrites.
	if _, err := st.Get(ctx, testAppUUID(), 1); err == nil || !strings.Contains(err.Error(), "no such table") {
		t.Errorf("Get with no table = %v, want the driver failure", err)
	}
	if _, err := st.Latest(ctx, testAppUUID()); err == nil || !strings.Contains(err.Error(), "no such table") {
		t.Errorf("Latest with no table = %v, want the driver failure", err)
	}
	if err := st.SetPinned(ctx, testAppUUID(), 1, true); problemCode(err) != httpx.CodeInternal {
		t.Errorf("SetPinned with no table = %v, want INTERNAL", err)
	}

	// A transaction that cannot even start (closed pool) is internal too.
	closed := newDB(t)
	if err := closed.Close(); err != nil {
		t.Fatal(err)
	}
	dead := NewStore(closed, signer, clk.Now)
	if _, err := dead.Create(ctx, testAppUUID(), testManifest(testAppUUID(), 0), "admin"); err == nil {
		t.Error("Create on a closed pool = nil, want an error")
	}
}

// errOf returns only the error of a value/error pair, for assertions that do not
// care about the value.
func errOf[T any](v T, err error) error { return err }

// richManifest builds a manifest whose objects really exist in the stack's object
// store, so Store.Create can reference them; only the storage schema version
// varies, which is what the migration-approval path compares (G-02).
func (s *deployStack) richManifest(appUUID string, schemaVersion int) *Manifest {
	s.t.Helper()
	m := testManifest(appUUID, 0)
	m.Targets = []string{"watchos", "ios"}
	m.EntryObject = s.putObject("cov2 migration entry")
	m.EntryBytes = int64(len("cov2 migration entry"))
	m.Assets = []Asset{}
	m.StorageSchemaVersion = schemaVersion
	m.SourceObject = ""
	return m
}

func TestCov2DeployWriteFailuresMapToInternal(t *testing.T) {
	// A trigger that refuses the write-transaction's first statement (the apps touch
	// that takes the SQLite write lock) is reported as a deployment failure, not a
	// constraint message.
	s := newDeployStack(t)
	s.devices()
	app := testAppUUID()
	insertApp(t, s.db, app, "com.example.cov2write")
	s.generation(app, []string{"watchos"}, "cov2 write bundle")
	ctx := s.ctx

	if _, err := s.db.Exec(`CREATE TRIGGER cov2_no_apps_update BEFORE UPDATE ON apps
		BEGIN SELECT RAISE(ABORT, 'cov2: apps update blocked'); END`); err != nil {
		t.Fatal(err)
	}
	_, err := s.dep.Deploy(ctx, devWatch, app, 1, "admin", false)
	mustCode(t, err, httpx.CodeInternal)
	if !strings.Contains(err.Error(), "lock") {
		t.Errorf("blocked lock error = %v, want the lock context", err)
	}
	if _, err := s.db.Exec(`DROP TRIGGER cov2_no_apps_update`); err != nil {
		t.Fatal(err)
	}

	if _, err := s.db.Exec(`CREATE TRIGGER cov2_no_deployment BEFORE INSERT ON deployments
		BEGIN SELECT RAISE(ABORT, 'cov2: deployment insert blocked'); END`); err != nil {
		t.Fatal(err)
	}
	_, err = s.dep.Deploy(ctx, devWatch, app, 1, "admin", false)
	mustCode(t, err, httpx.CodeInternal)
	if !strings.Contains(err.Error(), "deployment insert") {
		t.Errorf("blocked insert error = %v, want the insert context", err)
	}
	if _, err := s.db.Exec(`DROP TRIGGER cov2_no_deployment`); err != nil {
		t.Fatal(err)
	}

	// The apps touch that records the deployment is the last write; a trigger that
	// only fires when updated_at actually moves isolates it.
	if _, err := s.db.Exec(`UPDATE apps SET updated_at = '2020-01-01T00:00:00Z' WHERE id = ?`, app); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`CREATE TRIGGER cov2_no_touch BEFORE UPDATE ON apps
		WHEN NEW.updated_at <> OLD.updated_at
		BEGIN SELECT RAISE(ABORT, 'cov2: touch blocked'); END`); err != nil {
		t.Fatal(err)
	}
	_, err = s.dep.Deploy(ctx, devWatch, app, 1, "admin", false)
	mustCode(t, err, httpx.CodeInternal)
	if !strings.Contains(err.Error(), "touch app") {
		t.Errorf("blocked touch error = %v, want the touch context", err)
	}
	if _, err := s.db.Exec(`DROP TRIGGER cov2_no_touch`); err != nil {
		t.Fatal(err)
	}
	// Nothing was committed by the failed transactions: no deployment row exists.
	var n int
	if err := s.db.QueryRow(`SELECT count(*) FROM deployments`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("deployments after the failed transactions = %d, want 0", n)
	}
	if _, err := s.dep.Deploy(ctx, devWatch, app, 1, "admin", false); err != nil {
		t.Fatalf("deploy after clearing the triggers: %v", err)
	}
}

func TestCov2MigrationAuditFailure(t *testing.T) {
	s := newDeployStack(t)
	s.devices()
	app := testAppUUID()
	insertApp(t, s.db, app, "com.example.cov2audit")
	ctx := s.ctx

	low := s.richManifest(app, 1)
	if _, err := s.store.Create(ctx, app, low, "admin"); err != nil {
		t.Fatal(err)
	}
	high := s.richManifest(app, 5)
	if _, err := s.store.Create(ctx, app, high, "admin"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.dep.Deploy(ctx, devWatch, app, 2, "admin", false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`CREATE TRIGGER cov2_no_audit BEFORE INSERT ON audit_events
		BEGIN SELECT RAISE(ABORT, 'cov2: audit blocked'); END`); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := s.db.Exec(`DROP TRIGGER cov2_no_audit`); err != nil {
			t.Errorf("drop audit trigger: %v", err)
		}
	}()
	// A downgrade needs approval (G-02); with approval given, the audit write is
	// mandatory, and its failure aborts the deployment (A-04).
	_, err := s.dep.Deploy(ctx, devWatch, app, 1, "admin", false, true)
	mustCode(t, err, httpx.CodeInternal)
	if !strings.Contains(err.Error(), "audit") {
		t.Errorf("audit failure = %v, want the audit context", err)
	}
}
