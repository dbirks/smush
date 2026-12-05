package releases

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/dbirks/smush/internal/audit"
	"github.com/dbirks/smush/internal/httpx"
	"github.com/google/uuid"
)

// Generation is one immutable, signed release of an app. Objects (bundle,
// backend, source) are stored by callers; the row records the hashes.
type Generation struct {
	ID            string
	AppID         string
	Generation    int64
	Parent        *int64
	ManifestJSON  string
	ManifestHash  string
	Signature     string
	KeyID         string
	BundleObject  string
	BackendObject string
	SourceObject  string
	CreatedBy     string
	Pinned        bool
	CreatedAt     time.Time
}

// Signed returns the device-facing signed release envelope.
func (g *Generation) Signed() SignedRelease {
	return SignedRelease{Manifest: g.ManifestJSON, Signature: g.Signature, KeyID: g.KeyID, Alg: Alg}
}

// Store owns the generations table. Generation numbers are assigned per app in
// an IMMEDIATE transaction, so concurrent deploys get consecutive numbers.
type Store struct {
	db      *sql.DB
	signer  *Signer
	now     func() time.Time
	objects interface {
		Ref(context.Context, *sql.Tx, string) error
	}
}

// SetObjects enables transactional retention of generation artifacts.
func (st *Store) SetObjects(objects interface {
	Ref(context.Context, *sql.Tx, string) error
}) {
	st.objects = objects
}

// NewStore returns a Store signing with signer and stamping times from now.
func NewStore(db *sql.DB, signer *Signer, now func() time.Time) *Store {
	if now == nil {
		now = time.Now
	}
	return &Store{db: db, signer: signer, now: now}
}

// Create validates m, assigns the next generation for the app, signs the
// canonical bytes and stores the row. The caller's manifest is not modified;
// the assigned generation, parent, and createdAt are reflected in the returned
// Generation's ManifestJSON.
func (st *Store) Create(ctx context.Context, appUUID string, m *Manifest, createdBy string) (*Generation, error) {
	if m == nil {
		return nil, invalid("manifest", "manifest is nil")
	}
	if appUUID == "" {
		return nil, invalid("appUuid", "app uuid is required")
	}
	if m.AppUUID != appUUID {
		return nil, invalid("appUuid", "manifest appUuid %q does not match app %q", m.AppUUID, appUUID)
	}
	if createdBy == "" {
		return nil, invalid("createdBy", "createdBy is required")
	}
	// Key material is created outside the generation transaction: the signing
	// key insert must never block on the write lock we are about to take.
	if _, _, err := st.signer.EnsureKey(ctx); err != nil {
		return nil, err
	}
	key, err := st.signer.active(ctx)
	if err != nil {
		return nil, err
	}

	tx, err := st.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, httpx.Errorf(httpx.CodeInternal, "generation: %v", err)
	}
	defer tx.Rollback()
	// Acquire the SQLite write lock before reading the next generation number.
	if _, err := tx.ExecContext(ctx, `UPDATE apps SET id = id WHERE id = ?`, appUUID); err != nil {
		return nil, httpx.Errorf(httpx.CodeInternal, "generation: %v", err)
	}

	var exists int
	err = tx.QueryRowContext(ctx, `SELECT 1 FROM apps WHERE id = ?`, appUUID).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, httpx.Errorf(httpx.CodeNotFound, "unknown app %s", appUUID)
	}
	if err != nil {
		return nil, httpx.Errorf(httpx.CodeInternal, "generation: %v", err)
	}

	var maxGen int64
	if err := tx.QueryRowContext(ctx,
		`SELECT COALESCE(MAX(generation), 0) FROM generations WHERE app_id = ?`, appUUID).Scan(&maxGen); err != nil {
		return nil, httpx.Errorf(httpx.CodeInternal, "generation: %v", err)
	}

	next := *m
	next.Generation = maxGen + 1
	var parent *int64
	if maxGen > 0 {
		parent = &maxGen
		next.ParentGeneration = parent
	} else {
		next.ParentGeneration = nil
	}
	next.CreatedAt = formatTime(st.now())

	if err := ValidateManifest(&next); err != nil {
		return nil, err
	}
	canonical, err := Canonical(&next)
	if err != nil {
		return nil, err
	}
	hash := ManifestHash(canonical)
	sig := key.sign(canonical)
	id, err := newID()
	if err != nil {
		return nil, err
	}
	if st.objects != nil {
		hashes := []string{next.EntryObject, next.SourceObject, backendObject(next.Backend)}
		for _, asset := range next.Assets {
			hashes = append(hashes, asset.Hash)
		}
		seen := map[string]bool{}
		for _, hash := range hashes {
			if hash == "" || seen[hash] {
				continue
			}
			seen[hash] = true
			if err := st.objects.Ref(ctx, tx, hash); err != nil {
				return nil, httpx.Errorf(httpx.CodeNotFound, "generation artifact %s: %v", hash, err)
			}
		}
	}

	// The object columns are the manifest's own content hashes (B-03): the entry
	// bundle is NOT NULL and required by the manifest, backend and source objects
	// are stored only when the manifest declares them. The deploy pipeline has to
	// upload those objects before calling Create, so a row never points at a hash
	// that was not uploaded.
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO generations (id, app_id, generation, parent_generation, manifest_json, manifest_hash,
		   signature, key_id, source_object, bundle_object, backend_object, created_by, pinned, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, ?)`,
		id, appUUID, next.Generation, nullInt64(parent), string(canonical), hash, sig, key.id,
		nullStr(next.SourceObject), next.EntryObject, nullStr(backendObject(next.Backend)), createdBy, next.CreatedAt); err != nil {
		return nil, httpx.Errorf(httpx.CodeInternal, "generation insert: %v", err)
	}
	// G-01 / spec:181: publishing a release is an administrative change and a release action, so it
	// is journalled inside this transaction — a generation that cannot be audited does not commit.
	// The context is metadata only: no bundle, asset or manifest payload is stored.
	if e := audit.AdminTx(ctx, st.db, st.now, tx, "release.publish", appUUID, audit.OK, map[string]any{
		"generation": next.Generation, "appId": next.AppID, "manifestHash": hash,
		"entryBytes": next.EntryBytes, "storageSchemaVersion": next.StorageSchemaVersion,
		"createdBy": createdBy,
	}); e != nil {
		return nil, e
	}
	if err := tx.Commit(); err != nil {
		return nil, httpx.Errorf(httpx.CodeInternal, "generation commit: %v", err)
	}

	return &Generation{
		ID: id, AppID: appUUID, Generation: next.Generation, Parent: parent,
		ManifestJSON: string(canonical), ManifestHash: hash, Signature: sig, KeyID: key.id,
		BundleObject: next.EntryObject, BackendObject: backendObject(next.Backend), SourceObject: next.SourceObject,
		CreatedBy: createdBy, Pinned: false, CreatedAt: parseTime(next.CreatedAt),
	}, nil
}

// Get returns one generation, or a NOT_FOUND problem.
func (st *Store) Get(ctx context.Context, appUUID string, gen int64) (*Generation, error) {
	row := st.db.QueryRowContext(ctx, generationSelect+` WHERE app_id = ? AND generation = ?`, appUUID, gen)
	g, err := scanGeneration(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, httpx.Errorf(httpx.CodeNotFound, "app %s has no generation %d", appUUID, gen)
	}
	if err != nil {
		return nil, err
	}
	return g, nil
}

// List returns an app's generations, newest first.
func (st *Store) List(ctx context.Context, appUUID string) ([]Generation, error) {
	rows, err := st.db.QueryContext(ctx, generationSelect+` WHERE app_id = ? ORDER BY generation DESC`, appUUID)
	if err != nil {
		return nil, httpx.Errorf(httpx.CodeInternal, "generations: %v", err)
	}
	defer rows.Close()
	var out []Generation
	for rows.Next() {
		g, err := scanGeneration(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *g)
	}
	if err := rows.Err(); err != nil {
		return nil, httpx.Errorf(httpx.CodeInternal, "generations: %v", err)
	}
	return out, nil
}

// Latest returns the highest generation for the app, or a NOT_FOUND problem.
func (st *Store) Latest(ctx context.Context, appUUID string) (*Generation, error) {
	row := st.db.QueryRowContext(ctx, generationSelect+` WHERE app_id = ? ORDER BY generation DESC LIMIT 1`, appUUID)
	g, err := scanGeneration(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, httpx.Errorf(httpx.CodeNotFound, "app %s has no generations", appUUID)
	}
	if err != nil {
		return nil, err
	}
	return g, nil
}

// SetPinned marks a generation as pinned (immune to GC and cleanup); a
// NOT_FOUND problem is returned for an unknown generation.
func (st *Store) SetPinned(ctx context.Context, appUUID string, gen int64, pinned bool) error {
	res, err := st.db.ExecContext(ctx, `UPDATE generations SET pinned = ? WHERE app_id = ? AND generation = ?`,
		boolInt(pinned), appUUID, gen)
	if err != nil {
		return httpx.Errorf(httpx.CodeInternal, "generation pin: %v", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return httpx.Errorf(httpx.CodeInternal, "generation pin: %v", err)
	}
	if n == 0 {
		return httpx.Errorf(httpx.CodeNotFound, "app %s has no generation %d", appUUID, gen)
	}
	return nil
}

const generationSelect = `SELECT id, app_id, generation, parent_generation, manifest_json, manifest_hash,
	signature, key_id, bundle_object, COALESCE(backend_object, ''), COALESCE(source_object, ''),
	created_by, pinned, created_at FROM generations`

type scanner interface {
	Scan(dest ...any) error
}

func scanGeneration(s scanner) (*Generation, error) {
	var (
		g         Generation
		parent    sql.NullInt64
		backend   sql.NullString
		src       sql.NullString
		pinned    int
		createdAt string
	)
	err := s.Scan(&g.ID, &g.AppID, &g.Generation, &parent, &g.ManifestJSON, &g.ManifestHash,
		&g.Signature, &g.KeyID, &g.BundleObject, &backend, &src, &g.CreatedBy, &pinned, &createdAt)
	if err != nil {
		return nil, err
	}
	if parent.Valid {
		v := parent.Int64
		g.Parent = &v
	}
	g.BackendObject = backend.String
	g.SourceObject = src.String
	g.Pinned = pinned != 0
	g.CreatedAt = parseTime(createdAt)
	return &g, nil
}

func nullInt64(v *int64) any {
	if v == nil {
		return nil
	}
	return *v
}

func nullStr(v string) any {
	if v == "" {
		return nil
	}
	return v
}

// backendObject is the object hash for a declared backend: only content-addressed
// backends (wasm-js) have one; an OCI backend is pinned by image digest and
// records no object.
func backendObject(b *Backend) string {
	if b == nil {
		return ""
	}
	return b.Object
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// newID returns a UUIDv7 row id.
func newID() (string, error) {
	u, err := uuid.NewV7()
	if err != nil {
		return "", httpx.Errorf(httpx.CodeInternal, "generation id: %v", err)
	}
	return u.String(), nil
}

// parseTime reads a wire timestamp; a stored value that does not parse yields
// the zero time rather than an error, because generations are immutable rows
// written by this package.
func parseTime(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}
	}
	return t.UTC()
}
