package snapshots

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/dbirks/smush/internal/appdata"
	"github.com/dbirks/smush/internal/audit"
	"github.com/dbirks/smush/internal/objects"
	"github.com/dbirks/smush/internal/releases"
	"github.com/dbirks/smush/internal/store"
)

// Snapshot kinds (the snapshots.kind CHECK constraint also allows "full", which this server never
// writes: a combined export cannot state a single consistency scope).
const (
	KindData   = "data"
	KindConfig = "config"
)

// dataFormat tags the format of a data backup payload, recorded in the manifest and bound into the
// encrypted envelope's identity.
const dataFormat = "sqlite-vacuum-into"

// Consistency values recorded in snapshots.consistency (G-03).
const (
	ConsistencyTransactional   = "transactional"
	ConsistencyCrashConsistent = "crash-consistent"
	ConsistencyUnsupported     = "unsupported"
)

// DefaultKeep is the retention default: the last N good data snapshots per app (G-03).
const DefaultKeep = 10

const DefaultMaxConfigBackupAge = 30 * 24 * time.Hour

// DefaultMaxPayloadBytes bounds a snapshot payload read back into memory (64 MiB).
const DefaultMaxPayloadBytes int64 = 64 << 20

// Snapshot is one recorded export. Manifest describes what the object contains; the server never
// infers that from the bytes.
type Snapshot struct {
	ID          string         `json:"id"`
	AppID       string         `json:"appId"`
	Kind        string         `json:"kind"`
	ObjectHash  string         `json:"objectHash"`
	Consistency string         `json:"consistency"`
	Manifest    map[string]any `json:"manifest"`
	Pinned      bool           `json:"pinned"`
	CreatedBy   string         `json:"createdBy"`
	CreatedAt   time.Time      `json:"createdAt"`
}

// Encrypted reports whether the object must be decrypted before it can be read.
func (s Snapshot) Encrypted() bool { return boolAny(s.Manifest["encrypted"]) }

// KeyID returns the backup key id recorded in the manifest ("" when unencrypted).
func (s Snapshot) KeyID() string { return strAny(s.Manifest["keyId"]) }

// Options wires the service. DB, Objects and Apps are required; Keys is needed for encrypted exports
// and to restore them; Generations is needed for the diff/extract endpoints; Audit is required so
// every restore leaves a trail.
type Options struct {
	DB          *sql.DB
	Objects     *objects.Store
	Apps        *appdata.Manager
	Keys        KeySource
	Generations *releases.Store
	Audit       *audit.Log
	Now         func() time.Time

	// ServerID is this instance's stable UUID (the servers table) bound into every encrypted
	// backup's identity (M4-002). When empty the service resolves it from the servers table on
	// first use, inserting the row if the table is fresh (store.EnsureServer).
	ServerID string
	// Keep is how many recent data snapshots per app survive Prune. Default 10; never below 1, so
	// the sole recovery version is never deleted silently (G-03).
	Keep int
	// MaxConfigBackupAge limits config restore age; zero uses 30 days.
	MaxConfigBackupAge time.Duration
	// MaxPayloadBytes bounds a snapshot payload loaded into memory.
	MaxPayloadBytes int64
	// WorkDir holds scratch copies; defaults to <apps dataDir>/snapshots-tmp.
	WorkDir string
}

// Service creates and restores snapshots.
type Service struct {
	db   *sql.DB
	objs *objects.Store
	apps *appdata.Manager
	keys KeySource
	gens *releases.Store
	log  *audit.Log
	now  func() time.Time

	serverID           string
	keep               int
	maxConfigBackupAge time.Duration
	maxObject          int64
	workDir            string
}

// New validates o and returns the service.
func New(o Options) (*Service, error) {
	if o.DB == nil || o.Objects == nil || o.Apps == nil {
		return nil, errInternal("snapshots: db, object store and app data manager are required")
	}
	if o.Audit == nil {
		return nil, errInternal("snapshots: audit log is required")
	}
	now := o.Now
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	keep := o.Keep
	if keep == 0 {
		keep = DefaultKeep
	}
	if keep < 1 {
		return nil, errInvalid("snapshots: keep must be at least 1, got %d", o.Keep)
	}
	maxObj := o.MaxPayloadBytes
	if maxObj <= 0 {
		maxObj = DefaultMaxPayloadBytes
	}
	maxAge := o.MaxConfigBackupAge
	if maxAge == 0 {
		maxAge = DefaultMaxConfigBackupAge
	}
	if maxAge < 0 {
		return nil, errInvalid("snapshots: max config backup age must be positive")
	}
	work := o.WorkDir
	if work == "" {
		work = filepath.Join(o.Apps.DataDir(), "snapshots-tmp")
	}
	if err := os.MkdirAll(work, 0o700); err != nil {
		return nil, fmt.Errorf("snapshots: work dir: %w", err)
	}
	if err := os.Chmod(work, 0o700); err != nil {
		return nil, fmt.Errorf("snapshots: work dir mode: %w", err)
	}
	return &Service{
		db: o.DB, objs: o.Objects, apps: o.Apps, keys: o.Keys, gens: o.Generations, log: o.Audit, now: now,
		serverID: strings.TrimSpace(o.ServerID), keep: keep, maxConfigBackupAge: maxAge, maxObject: maxObj, workDir: work,
	}, nil
}

// instanceID returns this instance's stable id, the server half of a backup's source identity
// (M4-002). When Options.ServerID is empty it is resolved from the servers table (inserting the
// row on first run, as the api server does).
func (s *Service) instanceID(ctx context.Context) (string, error) {
	if s.serverID != "" {
		return s.serverID, nil
	}
	id, err := store.EnsureServer(ctx, s.db, s.now())
	if err != nil {
		return "", fmt.Errorf("snapshots: resolve server id: %w", err)
	}
	return id, nil
}

// Keep returns the configured retention count.
func (s *Service) Keep() int { return s.keep }

// CreateData takes a transactionally-consistent copy of the app's own data namespace with
// VACUUM INTO (G-03: never a byte copy of a live WAL database), optionally encrypts it, stores it as
// an object and records the snapshot row. When encrypt is true the envelope binds this server, the
// app and the new snapshot id as AEAD associated data (M4-002), so it cannot be replayed onto
// another server or another app's snapshot row.
func (s *Service) CreateData(ctx context.Context, appID string, by string, encrypt bool) (*Snapshot, error) {
	id, err := s.checkApp(ctx, appID)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(by) == "" {
		return nil, errInvalid("snapshots: created_by is required")
	}
	if encrypt && s.keys == nil {
		return nil, errUnavailable("snapshots: encryption requested but no key source is configured")
	}
	srvID, err := s.instanceID(ctx)
	if err != nil {
		return nil, err
	}
	db, err := s.apps.Open(id)
	if err != nil {
		return nil, err
	}
	scratch, err := s.scratch("data-*")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(scratch)

	copyPath := filepath.Join(scratch, "backup.db")
	if err := db.VacuumInto(ctx, copyPath); err != nil {
		return nil, err
	}
	plain, err := s.readPayload(copyPath)
	if err != nil {
		return nil, err
	}
	rows, err := s.countKV(ctx, copyPath)
	if err != nil {
		return nil, err
	}
	// The copy's kv revision guards the pre-restore backup of a restore (M4-006): the apply
	// aborts if the live namespace changed after this copy was taken.
	revision, err := s.revisionOf(ctx, copyPath)
	if err != nil {
		return nil, err
	}
	// The snapshot id is minted before sealing: it is part of the envelope's identity.
	snapID, err := newID()
	if err != nil {
		return nil, err
	}

	manifest := map[string]any{
		"kind":        KindData,
		"appUuid":     id,
		"format":      dataFormat,
		"serverId":    srvID,
		"encrypted":   encrypt,
		"plainHash":   objects.Hash(plain),
		"plainSize":   len(plain),
		"kvRows":      rows,
		"kvRevision":  revision,
		"sourcePath":  filepath.ToSlash(filepath.Join("apps", id, "data.db")),
		"createdBy":   by,
		"createdAt":   s.now().UTC().Format(time.RFC3339Nano),
		"consistency": ConsistencyTransactional,
	}
	stored := plain
	if encrypt {
		ident := envIdentity{V: identityVersion, ServerID: srvID, AppID: id, BackupID: snapID,
			Kind: KindData, Format: dataFormat}
		if stored, err = seal(ctx, s.keys, plain, ident); err != nil {
			return nil, err
		}
		manifest["keyId"] = mustKeyID(ctx, s.keys)
		manifest["storedSize"] = len(stored)
		zero(plain)
	}
	media := "application/vnd.smush.sqlite"
	if encrypt {
		media = "application/vnd.smush.sqlite+encrypted"
	}
	hash, err := s.objs.PutBytes(ctx, stored, media)
	if err != nil {
		return nil, err
	}
	manifest["objectHash"] = hash
	snap := &Snapshot{
		ID: snapID, AppID: id, Kind: KindData, ObjectHash: hash,
		Consistency: ConsistencyTransactional, Manifest: manifest, CreatedBy: by, CreatedAt: s.now(),
	}
	if err := s.record(ctx, snap); err != nil {
		return nil, err
	}
	s.auditEvent(ctx, "backup.create", snap.ID, audit.OK, map[string]any{
		"appId": id, "kind": KindData, "encrypt": encrypt, "plaintext": !encrypt, "objects": hash,
	})
	s.sweepScratch()
	return snap, nil
}

// List returns snapshots newest first, filtered by app (empty appID = every app).
func (s *Service) List(ctx context.Context, appID string) ([]Snapshot, error) {
	q := snapshotSelect
	args := []any{}
	if appID != "" {
		id, err := s.checkApp(ctx, appID)
		if err != nil {
			return nil, err
		}
		q += ` WHERE app_id = ?`
		args = append(args, id)
	}
	q += ` ORDER BY created_at DESC, id DESC`
	rows, err := s.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("snapshots: list: %w", err)
	}
	defer rows.Close()
	out := make([]Snapshot, 0, 8)
	for rows.Next() {
		snap, err := scanSnapshot(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *snap)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("snapshots: list rows: %w", err)
	}
	return out, nil
}

// Get returns one snapshot by id.
func (s *Service) Get(ctx context.Context, snapshotID string) (*Snapshot, error) {
	row := s.db.QueryRowContext(ctx, snapshotSelect+` WHERE id = ?`, strings.TrimSpace(snapshotID))
	snap, err := scanSnapshot(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errNotFound("no backup with id %q", redactID(snapshotID))
	}
	if err != nil {
		return nil, err
	}
	return snap, nil
}

// SetPinned marks a snapshot immune to Prune. Pinning the sole recovery version is the documented
// way to keep it past retention (G-03).
func (s *Service) SetPinned(ctx context.Context, snapshotID string, pinned bool) error {
	res, err := s.db.ExecContext(ctx, `UPDATE snapshots SET pinned = ? WHERE id = ?`, boolInt(pinned), strings.TrimSpace(snapshotID))
	if err != nil {
		return fmt.Errorf("snapshots: pin: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("snapshots: pin: %w", err)
	}
	if n == 0 {
		return errNotFound("no backup with id %q", redactID(snapshotID))
	}
	return nil
}

const snapshotSelect = `SELECT id, COALESCE(app_id, ''), kind, object_hash, consistency, manifest_json,
	pinned, created_by, created_at FROM snapshots`

func scanSnapshot(s interface{ Scan(dest ...any) error }) (*Snapshot, error) {
	var (
		snap       Snapshot
		manifest   string
		pinned     int
		createdStr string
	)
	if err := s.Scan(&snap.ID, &snap.AppID, &snap.Kind, &snap.ObjectHash, &snap.Consistency,
		&manifest, &pinned, &snap.CreatedBy, &createdStr); err != nil {
		return nil, fmt.Errorf("snapshots: scan: %w", err)
	}
	snap.Pinned = pinned != 0
	if err := json.Unmarshal([]byte(manifest), &snap.Manifest); err != nil {
		return nil, errInternal("snapshots: snapshot %s has an unparsable manifest: %v", snap.ID, err)
	}
	if t, err := time.Parse(time.RFC3339Nano, createdStr); err == nil {
		snap.CreatedAt = t.UTC()
	} else {
		snap.CreatedAt = time.Unix(0, 0).UTC()
	}
	return &snap, nil
}

// record refs the object and inserts the row in one transaction, so GC can never collect an object
// that a snapshot row has just started to reference.
func (s *Service) record(ctx context.Context, snap *Snapshot) error {
	manifest, err := json.Marshal(snap.Manifest)
	if err != nil {
		return errInternal("snapshots: manifest is not serialisable: %v", err)
	}
	return store.Tx(ctx, s.db, func(tx *sql.Tx) error {
		if err := s.objs.Ref(ctx, tx, snap.ObjectHash); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx,
			`INSERT INTO snapshots (id, app_id, kind, object_hash, consistency, manifest_json, pinned, created_by, created_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			snap.ID, nullStr(snap.AppID), snap.Kind, snap.ObjectHash, snap.Consistency, string(manifest),
			boolInt(snap.Pinned), snap.CreatedBy, snap.CreatedAt.UTC().Format(time.RFC3339Nano))
		if err != nil {
			return fmt.Errorf("snapshots: insert row: %w", err)
		}
		return nil
	})
}

// checkApp validates the app id and confirms the app exists; ids are stored canonical.
func (s *Service) checkApp(ctx context.Context, appID string) (string, error) {
	id, err := uuid.Parse(strings.TrimSpace(appID))
	if err != nil {
		return "", errInvalid("snapshots: app id is not a UUID")
	}
	var one int
	err = s.db.QueryRowContext(ctx, `SELECT 1 FROM apps WHERE id = ?`, id.String()).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return "", errNotFound("no app with id %s", id)
	}
	if err != nil {
		return "", fmt.Errorf("snapshots: look up app: %w", err)
	}
	return id.String(), nil
}

// scratch returns a fresh 0700 directory for a temporary database copy.
func (s *Service) scratch(prefix string) (string, error) {
	dir, err := os.MkdirTemp(s.workDir, prefix)
	if err != nil {
		return "", fmt.Errorf("snapshots: scratch dir: %w", err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		_ = os.RemoveAll(dir)
		return "", fmt.Errorf("snapshots: scratch dir mode: %w", err)
	}
	return dir, nil
}

// readPayload reads a scratch database copy into memory, refusing anything oversized.
func (s *Service) readPayload(path string) ([]byte, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("snapshots: stat backup copy: %w", err)
	}
	if fi.Size() > s.maxObject {
		return nil, errQuota("snapshots: backup copy is %d bytes, limit %d bytes", fi.Size(), s.maxObject)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("snapshots: read backup copy: %w", err)
	}
	return b, nil
}

// revisionOf opens a scratch copy read-only and digests its kv content; the digest also proves
// the copy is a readable SQLite database with the app-data schema.
func (s *Service) revisionOf(ctx context.Context, path string) (string, error) {
	db, err := appdata.OpenFile(ctx, path)
	if err != nil {
		return "", err
	}
	defer db.Close()
	return db.Revision(ctx)
}

// countKV opens the scratch copy read-only and counts its kv rows, which also proves the copy is a
// readable SQLite database.
func (s *Service) countKV(ctx context.Context, path string) (int64, error) {
	db, err := appdata.OpenFile(ctx, path)
	if err != nil {
		return 0, err
	}
	defer db.Close()
	return db.Count(ctx)
}

// payloadFile materialises a snapshot's plaintext payload as a file and returns its path. The caller
// removes it (typically by removing the returned directory).
func (s *Service) payloadFile(ctx context.Context, snap *Snapshot) (dir, path string, err error) {
	raw, err := s.objs.ReadAll(ctx, snap.ObjectHash, s.maxObject)
	if err != nil {
		return "", "", err
	}
	plain := raw
	if snap.Encrypted() {
		var ident envIdentity
		if plain, _, ident, err = openEnvelope(ctx, s.keys, raw, s.maxObject); err != nil {
			return "", "", err
		}
		if err := s.checkIdentity(ctx, snap, ident); err != nil {
			return "", "", err
		}
	}
	// The manifest records the hash of the plaintext payload, so a swapped or truncated object is
	// caught whether or not the export is encrypted.
	if want := strAny(snap.Manifest["plainHash"]); want != "" {
		if got := objects.Hash(plain); got != want {
			return "", "", errIncompatible("snapshots: backup payload hashes %s, manifest says %s", got, want)
		}
	}
	dir, err = s.scratch("payload-*")
	if err != nil {
		return "", "", err
	}
	path = filepath.Join(dir, "payload.db")
	if err := os.WriteFile(path, plain, 0o600); err != nil {
		os.RemoveAll(dir)
		return "", "", fmt.Errorf("snapshots: write payload: %w", err)
	}
	return dir, path, nil
}

// checkIdentity verifies the envelope's source identity against the snapshot row and this server
// (M4-002), before a restore is planned or applied. A backup sealed on another server, or whose
// row was re-pointed at another app, is refused with a clear error.
func (s *Service) checkIdentity(ctx context.Context, snap *Snapshot, ident envIdentity) error {
	srv, err := s.instanceID(ctx)
	if err != nil {
		return err
	}
	switch {
	case ident.ServerID != srv:
		return errIncompatible("snapshots: backup %s was created on server %s, not this server (%s); cross-server restore requires a separately authorized migration",
			redactID(snap.ID), redactID(ident.ServerID), redactID(srv))
	case ident.AppID != snap.AppID:
		return errIncompatible("snapshots: backup %s belongs to app %s but its snapshot row names app %s; refusing to restore into the wrong app",
			redactID(snap.ID), redactID(ident.AppID), redactID(snap.AppID))
	case ident.BackupID != snap.ID:
		return errIncompatible("snapshots: backup %s carries the identity of backup %s; the payload does not match its row",
			redactID(snap.ID), redactID(ident.BackupID))
	case ident.Kind != snap.Kind:
		return errIncompatible("snapshots: backup %s payload has kind %q, its row has kind %q",
			redactID(snap.ID), ident.Kind, snap.Kind)
	}
	if want := strAny(snap.Manifest["format"]); want != "" && ident.Format != want {
		return errIncompatible("snapshots: backup %s payload has format %q, its row has format %q",
			redactID(snap.ID), ident.Format, want)
	}
	return nil
}

// auditEvent appends an event. A failed audit write is reported on stderr rather than losing a
// snapshot the caller already asked for, but callers that audit inside a transaction use audit.Log
// directly.
func (s *Service) auditEvent(ctx context.Context, action, target, outcome string, ectx map[string]any) {
	if err := s.log.Record(ctx, audit.Event{
		Action: action, Target: target, Outcome: outcome, Context: ectx, At: s.now(),
	}); err != nil {
		fmt.Fprintf(os.Stderr, "snapshots: audit %s failed: %v\n", action, err)
	}
}

// sweepScratch drops scratch copies left by a crash; anything still in flight is younger than the
// cutoff.
func (s *Service) sweepScratch() {
	entries, err := os.ReadDir(s.workDir)
	if err != nil {
		return
	}
	cutoff := s.now().Add(-time.Hour)
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		info, ierr := e.Info()
		if ierr != nil || info.ModTime().After(cutoff) {
			continue
		}
		_ = os.RemoveAll(filepath.Join(s.workDir, e.Name()))
	}
}

// mustKeyID returns the active key id for the manifest, ignoring errors already handled by seal.
func mustKeyID(ctx context.Context, ks KeySource) string {
	id, _, err := ks.CurrentKey(ctx)
	if err != nil {
		return ""
	}
	return id
}

// newID mints a snapshot id. uuid.NewV7 only fails when the system RNG is broken, in which case
// every other step of the backup would fail too, so the failure is surfaced rather than papered over.
func newID() (string, error) {
	u, err := uuid.NewV7()
	if err != nil {
		return "", errInternal("snapshots: cannot generate a snapshot id: %v", err)
	}
	return u.String(), nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func nullStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func strAny(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func boolAny(v any) bool {
	if b, ok := v.(bool); ok {
		return b
	}
	return false
}
