package snapshots

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/dbirks/smush/internal/audit"
	"github.com/dbirks/smush/internal/objects"
	"github.com/dbirks/smush/internal/store"
)

// M4-009: configuration backups are restorable. A config restore re-inserts the exported rows
// (app, generation metadata, live grants, app configs, deployments) by their original ids, using
// INSERT ... ON CONFLICT(id) DO NOTHING: a restore never overwrites or un-revokes anything, so
// revocations made after the export stay in place and live rows win on any conflict. Key material,
// tokens, sessions, audit events and device records are never part of the export and are never
// touched here.
//
// Grant expiry is enforced, not dropped (RR5-002): an exported grant is restored only while its
// expiry is in the future, and it keeps that original expiry. A grant exported without any
// expiry information (a v1 export predating the expiresAt field) is never re-granted: the plan
// reports it as skipped with reason "expiry unknown; re-grant required".

// configExportDoc is the shape of a smush-config-export-v1 payload. Decoding is strict: an export
// whose format added or renamed a section is refused rather than partially restored.
type configExportDoc struct {
	Format      string           `json:"format"`
	AppUUID     string           `json:"appUuid"`
	ExportedAt  string           `json:"exportedAt"`
	Omitted     map[string]any   `json:"omitted"`
	Apps        []configAppRow   `json:"apps"`
	Generations []configGenRow   `json:"generations"`
	Grants      []configGrantRow `json:"grants"`
	AppConfigs  []configCfgRow   `json:"appConfigs"`
	Deployments []configDepRow   `json:"deployments"`
}

type configAppRow struct {
	ID          string `json:"id"`
	AppKey      string `json:"app_key"`
	Slug        string `json:"slug"`
	DisplayName string `json:"display_name"`
	IsLauncher  int    `json:"is_launcher"`
	Status      string `json:"status"`
	CreatedAt   string `json:"created_at"`
	UpdatedAt   string `json:"updated_at"`
}

type configGenRow struct {
	ID               string `json:"id"`
	Generation       int64  `json:"generation"`
	ParentGeneration *int64 `json:"parent_generation"`
	ManifestJSON     string `json:"manifest_json"`
	ManifestHash     string `json:"manifest_hash"`
	Signature        string `json:"signature"`
	KeyID            string `json:"key_id"`
	SourceObject     string `json:"source_object"`
	BundleObject     string `json:"bundle_object"`
	BackendObject    string `json:"backend_object"`
	CreatedBy        string `json:"created_by"`
	Pinned           int    `json:"pinned"`
	CreatedAt        string `json:"created_at"`
}

// expiryField is the exported grant expiry. It distinguishes an absent JSON field (a legacy v1
// export predating the field, present=false) from an explicit null (the grant never expires,
// present=true with an empty value): encoding/json decodes both into a nil pointer, which would
// make a legacy export indistinguishable from a permanent grant (RR5-002).
type expiryField struct {
	present bool
	value   string // "" when the field is null
}

// UnmarshalJSON marks the field present even when the value is null.
func (f *expiryField) UnmarshalJSON(b []byte) error {
	f.present = true
	if bytes.Equal(bytes.TrimSpace(b), []byte("null")) {
		f.value = ""
		return nil
	}
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	f.value = s
	return nil
}

type configGrantRow struct {
	ID          string `json:"id"`
	Capability  string `json:"capability"`
	Decision    string `json:"decision"`
	Constraints string `json:"constraints"`
	DeviceID    string `json:"device_id"`
	CreatedBy   string `json:"created_by"`
	CreatedAt   string `json:"created_at"`
	// ExpiresAt is the grant's expiry as exported (null = the grant never expires).
	ExpiresAt expiryField `json:"expiresAt"`
}

type configCfgRow struct {
	ID         string `json:"id"`
	DeviceID   string `json:"device_id"`
	Version    int64  `json:"version"`
	ValuesJSON string `json:"values_json"`
	CreatedBy  string `json:"created_by"`
	CreatedAt  string `json:"created_at"`
}

type configDepRow struct {
	ID                 string  `json:"id"`
	DeviceID           string  `json:"device_id"`
	Sequence           int64   `json:"sequence"`
	DesiredGeneration  int64   `json:"desired_generation"`
	ObservedGeneration *int64  `json:"observed_generation"`
	Status             string  `json:"status"`
	Detail             *string `json:"detail"`
	IsRollback         int     `json:"is_rollback"`
	CreatedBy          string  `json:"created_by"`
	CreatedAt          string  `json:"created_at"`
	UpdatedAt          string  `json:"updated_at"`
}

// ConfigConflict is one exported row that a restore does not insert, with the reason: the row
// already exists (live state wins, revocations included), a reference it needs is absent, or the
// grant has lapsed or carries no expiry information (RR5-002), in which case a fresh grant is
// required.
type ConfigConflict struct {
	Table  string `json:"table"`
	ID     string `json:"id"`
	Reason string `json:"reason"`
}

// ConfigRestorePlan is the dry-run result and, with PreRestoreBackup set, the receipt of an applied
// config restore.
type ConfigRestorePlan struct {
	SnapshotID string `json:"snapshotId"`
	AppID      string `json:"appId"`
	// WouldWrite counts rows the restore inserts (applied run) or would insert (dry run).
	WouldWrite int              `json:"wouldWrite"`
	Conflicts  []ConfigConflict `json:"conflicts"`
	// PreRestoreBackup is the config snapshot of the state before applying (empty on a dry run and
	// when the app row itself is absent, because then there is nothing left to back up).
	PreRestoreBackup string `json:"preRestoreBackup,omitempty"`
}

// configRow is one parsed export row and its planned disposition.
type configRow struct {
	table string
	id    string
	skip  string // non-empty: the row is not inserted and this is why
}

// loadConfigExport reads a config snapshot's payload and validates it: the object must hash to the
// manifest, parse strictly as a config export of the current format, and name the app the row does.
func (s *Service) loadConfigExport(ctx context.Context, snap *Snapshot, allowOld bool) (*configExportDoc, error) {
	if snap.Kind != KindConfig {
		return nil, errInvalid("snapshots: backup %s has kind %q; only %q backups can be restored as configuration",
			redactID(snap.ID), snap.Kind, KindConfig)
	}
	if !allowOld && s.now().Sub(snap.CreatedAt) > s.maxConfigBackupAge {
		return nil, errConflict("snapshots: config backup exceeds maximum restore age of %s", s.maxConfigBackupAge)
	}
	raw, err := s.objs.ReadAll(ctx, snap.ObjectHash, s.maxObject)
	if err != nil {
		return nil, err
	}
	if want := strAny(snap.Manifest["plainHash"]); want != "" && want != objects.Hash(raw) {
		return nil, errIncompatible("snapshots: config export hashes %s, manifest says %s", objects.Hash(raw), want)
	}
	var doc configExportDoc
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&doc); err != nil {
		return nil, errIncompatible("snapshots: config export is not valid JSON: %v", err)
	}
	if doc.Format != configFormat {
		return nil, errIncompatible("snapshots: config export has format %q, want %q", redactID(doc.Format), configFormat)
	}
	if doc.AppUUID == "" {
		return nil, errIncompatible("snapshots: config export names no app")
	}
	if snap.AppID != "" && snap.AppID != doc.AppUUID {
		return nil, errIncompatible("snapshots: config export names app %s but its snapshot row names app %s",
			redactID(doc.AppUUID), redactID(snap.AppID))
	}
	return &doc, nil
}

// planConfigRows validates every row of the export and decides per row whether a restore inserts
// it or skips it with a reported reason. Structural problems (missing ids, wrong enum values, an
// app row that would collide) are hard errors.
func (s *Service) planConfigRows(ctx context.Context, doc *configExportDoc, snap *Snapshot) ([]configRow, error) {
	var (
		rows  []configRow
		add   = func(table, id, skip string) { rows = append(rows, configRow{table: table, id: id, skip: skip}) }
		exist = func(q string, args ...any) (bool, error) {
			var one int
			err := s.db.QueryRowContext(ctx, q, args...).Scan(&one)
			if errors.Is(err, sql.ErrNoRows) {
				return false, nil
			}
			if err != nil {
				return false, fmt.Errorf("snapshots: %w", err)
			}
			return true, nil
		}
		devicePresent = func(deviceID string) (bool, error) {
			return exist(`SELECT 1 FROM devices WHERE id = ?`, deviceID)
		}
	)

	if len(doc.Apps) != 1 {
		return nil, errIncompatible("snapshots: config export holds %d app rows, want exactly 1", len(doc.Apps))
	}
	app := doc.Apps[0]
	if app.ID != doc.AppUUID {
		return nil, errIncompatible("snapshots: config export app row has id %s, export names app %s",
			redactID(app.ID), redactID(doc.AppUUID))
	}
	if app.Status != "active" && app.Status != "archived" {
		return nil, errIncompatible("snapshots: config export app row has status %q", redactID(app.Status))
	}
	if app.AppKey == "" || app.Slug == "" || app.DisplayName == "" {
		return nil, errIncompatible("snapshots: config export app row is incomplete")
	}
	if present, err := exist(`SELECT 1 FROM apps WHERE id = ?`, app.ID); err != nil {
		return nil, err
	} else if present {
		add("apps", app.ID, "already exists")
	} else {
		if other, err := exist(`SELECT 1 FROM apps WHERE app_key = ? AND id <> ?`, app.AppKey, app.ID); err != nil {
			return nil, err
		} else if other {
			return nil, errIncompatible("snapshots: app_key %q is already used by another app on this server", redactID(app.AppKey))
		}
		if other, err := exist(`SELECT 1 FROM apps WHERE slug = ? AND id <> ?`, app.Slug, app.ID); err != nil {
			return nil, err
		} else if other {
			return nil, errIncompatible("snapshots: app slug %q is already used by another app on this server", redactID(app.Slug))
		}
		add("apps", app.ID, "")
	}

	for _, g := range doc.Generations {
		if g.ID == "" {
			return nil, errIncompatible("snapshots: config export holds a generation row without an id")
		}
		if g.ManifestJSON == "" || g.ManifestHash == "" || g.KeyID == "" {
			return nil, errIncompatible("snapshots: generation %s in the config export is incomplete", redactID(g.ID))
		}
		if present, err := exist(`SELECT 1 FROM generations WHERE id = ?`, g.ID); err != nil {
			return nil, err
		} else if present {
			add("generations", g.ID, "already exists")
			continue
		}
		if present, err := exist(`SELECT 1 FROM signing_keys WHERE key_id = ?`, g.KeyID); err != nil {
			return nil, err
		} else if !present {
			add("generations", g.ID, fmt.Sprintf("signing key %s is not present on this server", redactID(g.KeyID)))
			continue
		}
		if used, err := exist(`SELECT 1 FROM generations WHERE app_id = ? AND generation = ? AND id <> ?`,
			doc.AppUUID, g.Generation, g.ID); err != nil {
			return nil, err
		} else if used {
			add("generations", g.ID, fmt.Sprintf("generation %d already exists for this app", g.Generation))
			continue
		}
		add("generations", g.ID, "")
	}

	for _, g := range doc.Grants {
		if g.ID == "" {
			return nil, errIncompatible("snapshots: config export holds a grant row without an id")
		}
		if g.Decision != "allow" && g.Decision != "deny" {
			return nil, errIncompatible("snapshots: grant %s in the config export has decision %q",
				redactID(g.ID), redactID(g.Decision))
		}
		if present, err := exist(`SELECT 1 FROM grants WHERE id = ?`, g.ID); err != nil {
			return nil, err
		} else if present {
			// The row exists — revoked or not — so a restore leaves it exactly as it is: this is
			// how current revocations are preserved (G-03: never restore revocation state).
			add("grants", g.ID, "already exists")
			continue
		}
		reason, err := grantRevocationReason(ctx, s.db, snap.CreatedAt, g.ID)
		if err != nil {
			return nil, err
		}
		if reason != "" {
			add("grants", g.ID, reason)
			continue
		}
		if !g.ExpiresAt.present {
			// No expiry information at all (a v1 export predating the field): the original time
			// limit cannot be established, so the grant fails closed and needs re-authorization
			// (RR5-002).
			add("grants", g.ID, "expiry unknown; re-grant required")
			continue
		}
		expires, perr := grantExpiry(g.ExpiresAt)
		if perr != nil {
			return nil, errIncompatible("snapshots: grant %s in the config export has unparseable expiresAt %q",
				redactID(g.ID), g.ExpiresAt.value)
		}
		if expires != nil && !expires.After(s.now()) {
			// Lapsed at restore time: re-granting it would extend the capability past its time
			// limit (RR5-002).
			add("grants", g.ID, "expired")
			continue
		}
		if g.DeviceID != "" {
			if present, err := devicePresent(g.DeviceID); err != nil {
				return nil, err
			} else if !present {
				add("grants", g.ID, fmt.Sprintf("device %s is not present on this server", redactID(g.DeviceID)))
				continue
			}
		}
		add("grants", g.ID, "")
	}

	for _, c := range doc.AppConfigs {
		if c.ID == "" {
			return nil, errIncompatible("snapshots: config export holds an app config row without an id")
		}
		if c.ValuesJSON == "" {
			return nil, errIncompatible("snapshots: app config %s in the config export has no values", redactID(c.ID))
		}
		if present, err := exist(`SELECT 1 FROM app_configs WHERE id = ?`, c.ID); err != nil {
			return nil, err
		} else if present {
			add("appConfigs", c.ID, "already exists")
			continue
		}
		if c.DeviceID != "" {
			if present, err := devicePresent(c.DeviceID); err != nil {
				return nil, err
			} else if !present {
				add("appConfigs", c.ID, fmt.Sprintf("device %s is not present on this server", redactID(c.DeviceID)))
				continue
			}
		}
		add("appConfigs", c.ID, "")
	}

	for _, d := range doc.Deployments {
		if d.ID == "" {
			return nil, errIncompatible("snapshots: config export holds a deployment row without an id")
		}
		if d.DeviceID == "" {
			return nil, errIncompatible("snapshots: deployment %s in the config export has no device", redactID(d.ID))
		}
		switch d.Status {
		case "queued", "downloading", "blocked", "activating", "healthy", "failed", "rolled_back":
		default:
			return nil, errIncompatible("snapshots: deployment %s in the config export has status %q",
				redactID(d.ID), redactID(d.Status))
		}
		if present, err := exist(`SELECT 1 FROM deployments WHERE id = ?`, d.ID); err != nil {
			return nil, err
		} else if present {
			add("deployments", d.ID, "already exists")
			continue
		}
		if present, err := devicePresent(d.DeviceID); err != nil {
			return nil, err
		} else if !present {
			add("deployments", d.ID, fmt.Sprintf("device %s is not present on this server", redactID(d.DeviceID)))
			continue
		}
		if used, err := exist(`SELECT 1 FROM deployments WHERE device_id = ? AND app_id = ? AND sequence = ? AND id <> ?`,
			d.DeviceID, doc.AppUUID, d.Sequence, d.ID); err != nil {
			return nil, err
		} else if used {
			add("deployments", d.ID, fmt.Sprintf("deployment sequence %d for this device is already used", d.Sequence))
			continue
		}
		add("deployments", d.ID, "")
	}
	return rows, nil
}

// conflictsOf turns skipped rows into the plan's conflict report.
func conflictsOf(rows []configRow) []ConfigConflict {
	out := []ConfigConflict{}
	for _, r := range rows {
		if r.skip != "" {
			out = append(out, ConfigConflict{Table: r.table, ID: r.id, Reason: r.skip})
		}
	}
	return out
}

// PlanConfigRestore is the dry run (G-03, AC-16): it validates the export and reports which rows a
// restore would insert and which are skipped with their reason. Nothing is modified and no
// pre-restore backup is taken.
func (s *Service) PlanConfigRestore(ctx context.Context, snapshotID string, allowOld ...bool) (*ConfigRestorePlan, error) {
	snap, err := s.Get(ctx, snapshotID)
	if err != nil {
		return nil, err
	}
	doc, err := s.loadConfigExport(ctx, snap, len(allowOld) > 0 && allowOld[0])
	if err != nil {
		return nil, err
	}
	rows, err := s.planConfigRows(ctx, doc, snap)
	if err != nil {
		return nil, err
	}
	plan := &ConfigRestorePlan{SnapshotID: snap.ID, AppID: doc.AppUUID, Conflicts: conflictsOf(rows)}
	for _, r := range rows {
		if r.skip == "" {
			plan.WouldWrite++
		}
	}
	return plan, nil
}

// RestoreConfig applies a configuration backup (M4-009). It refuses to run without confirm=true,
// validates the export, takes a pre-restore configuration backup, then re-inserts the exported rows
// by id in one transaction without ever overwriting an existing row: revocations, live configs and
// newer deployments are preserved, and the run is audited.
func (s *Service) RestoreConfig(ctx context.Context, snapshotID string, confirm bool, by string, allowOld ...bool) (*ConfigRestorePlan, error) {
	if !confirm {
		return nil, errInvalid("snapshots: config restore requires confirm=true; run the dry run first")
	}
	if strings.TrimSpace(by) == "" {
		return nil, errInvalid("snapshots: created_by is required")
	}
	snap, err := s.Get(ctx, snapshotID)
	if err != nil {
		return nil, err
	}
	doc, err := s.loadConfigExport(ctx, snap, len(allowOld) > 0 && allowOld[0])
	if err != nil {
		return nil, err
	}
	rows, err := s.planConfigRows(ctx, doc, snap)
	if err != nil {
		return nil, err
	}

	// Pre-restore backup of the current configuration so the restore itself can be rolled back.
	// When the app row is gone the configuration is already lost and there is nothing to back up.
	var preID string
	backupSkipped := false
	if present, err := s.appExists(ctx, doc.AppUUID); err != nil {
		return nil, err
	} else if present {
		pre, err := s.CreateConfig(ctx, doc.AppUUID, by)
		if err != nil {
			return nil, err
		}
		preID = pre.ID
	} else {
		backupSkipped = true
	}

	inserted, err := s.applyConfigRows(ctx, snap, doc, rows)
	ctxEvent := map[string]any{
		"appId": doc.AppUUID, "preRestoreBackup": preID, "inserted": inserted, "skipped": len(conflictsOf(rows)),
	}
	if backupSkipped {
		ctxEvent["preRestoreBackupSkipped"] = "app row absent"
	}
	if err != nil {
		s.auditEvent(ctx, "backup.restore-config", snap.ID, audit.Error, ctxEvent)
		return nil, err
	}
	plan := &ConfigRestorePlan{
		SnapshotID: snap.ID, AppID: doc.AppUUID, WouldWrite: int(inserted),
		Conflicts: conflictsOf(rows), PreRestoreBackup: preID,
	}
	s.auditEvent(ctx, "backup.restore-config", snap.ID, audit.OK, ctxEvent)
	return plan, nil
}

// applyConfigRows rechecks revocation evidence in the transaction that inserts rows.
func (s *Service) applyConfigRows(ctx context.Context, snap *Snapshot, doc *configExportDoc, rows []configRow) (int64, error) {
	var inserted int64
	err := store.Tx(ctx, s.db, func(tx *sql.Tx) error {
		for i := range rows {
			r := &rows[i]
			if r.skip != "" {
				continue
			}
			if r.table == "grants" {
				reason, err := grantRevocationReason(ctx, tx, snap.CreatedAt, r.id)
				if err != nil {
					return err
				}
				if reason != "" {
					r.skip = reason
					continue
				}
			}
			n, err := s.insertConfigRow(ctx, tx, *r, doc)
			if err != nil {
				return err
			}
			inserted += n
		}
		return nil
	})
	return inserted, err
}

// insertConfigRow inserts one export row by id, skipping it when a concurrent writer won the race.
// Only the five exported tables are ever written; nothing else is touched.
func (s *Service) insertConfigRow(ctx context.Context, tx *sql.Tx, r configRow, doc *configExportDoc) (int64, error) {
	switch r.table {
	case "apps":
		a := doc.Apps[0]
		res, err := tx.ExecContext(ctx,
			`INSERT INTO apps (id, app_key, slug, display_name, is_launcher, status, created_at, updated_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT(id) DO NOTHING`,
			a.ID, a.AppKey, a.Slug, a.DisplayName, a.IsLauncher, a.Status, a.CreatedAt, a.UpdatedAt)
		return affected(res, err, "app row")
	case "generations":
		for _, g := range doc.Generations {
			if g.ID != r.id {
				continue
			}
			res, err := tx.ExecContext(ctx,
				`INSERT INTO generations (id, app_id, generation, parent_generation, manifest_json, manifest_hash,
				 signature, key_id, source_object, bundle_object, backend_object, created_by, pinned, created_at)
				 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT(id) DO NOTHING`,
				g.ID, doc.AppUUID, g.Generation, g.ParentGeneration, g.ManifestJSON, g.ManifestHash, g.Signature,
				g.KeyID, nullStr(g.SourceObject), g.BundleObject, nullStr(g.BackendObject), g.CreatedBy, g.Pinned, g.CreatedAt)
			return affected(res, err, "generation row")
		}
	case "grants":
		for _, g := range doc.Grants {
			if g.ID != r.id {
				continue
			}
			res, err := tx.ExecContext(ctx,
				`INSERT INTO grants (id, app_id, device_id, capability, decision, constraints, expires_at,
				 created_by, created_at)
				 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT(id) DO NOTHING`,
				g.ID, doc.AppUUID, nullStr(g.DeviceID), g.Capability, g.Decision, g.Constraints,
				grantExpiryValue(g.ExpiresAt), g.CreatedBy, g.CreatedAt)
			return affected(res, err, "grant row")
		}
	case "appConfigs":
		for _, c := range doc.AppConfigs {
			if c.ID != r.id {
				continue
			}
			res, err := tx.ExecContext(ctx,
				`INSERT INTO app_configs (id, app_id, device_id, version, values_json, created_by, created_at)
				 VALUES (?, ?, ?, ?, ?, ?, ?) ON CONFLICT(id) DO NOTHING`,
				c.ID, doc.AppUUID, nullStr(c.DeviceID), c.Version, c.ValuesJSON, c.CreatedBy, c.CreatedAt)
			return affected(res, err, "app config row")
		}
	case "deployments":
		for _, d := range doc.Deployments {
			if d.ID != r.id {
				continue
			}
			res, err := tx.ExecContext(ctx,
				`INSERT INTO deployments (id, device_id, app_id, sequence, desired_generation, observed_generation,
				 status, detail, is_rollback, created_by, created_at, updated_at)
				 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT(id) DO NOTHING`,
				d.ID, d.DeviceID, doc.AppUUID, d.Sequence, d.DesiredGeneration, d.ObservedGeneration, d.Status,
				d.Detail, d.IsRollback, d.CreatedBy, d.CreatedAt, d.UpdatedAt)
			return affected(res, err, "deployment row")
		}
	}
	return 0, errInternal("snapshots: no export rows for table %q", r.table)
}

// grantExpiry parses an exported expiry value: no value (JSON null) means the grant never
// expires; anything else must parse as a timestamp.
func grantExpiry(f expiryField) (*time.Time, error) {
	if f.value == "" {
		return nil, nil
	}
	t, err := time.Parse(time.RFC3339Nano, f.value)
	if err != nil {
		return nil, err
	}
	return &t, nil
}

// grantExpiryValue turns an exported expiresAt into the stored column value (NULL for "no
// expiry").
func grantExpiryValue(f expiryField) any {
	if f.value == "" {
		return nil
	}
	return f.value
}

// affected reports RowsAffected, mapping driver errors to a problem.
func affected(res sql.Result, err error, what string) (int64, error) {
	if err != nil {
		return 0, fmt.Errorf("snapshots: insert %s: %w", what, err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("snapshots: insert %s rows affected: %w", what, err)
	}
	return n, nil
}

func (s *Service) appExists(ctx context.Context, appID string) (bool, error) {
	var one int
	err := s.db.QueryRowContext(ctx, `SELECT 1 FROM apps WHERE id = ?`, appID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("snapshots: look up app: %w", err)
	}
	return true, nil
}

// grantRevocationReason uses only local server state, never export claims.
func grantRevocationReason(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, created time.Time, id string) (string, error) {
	const unavailable = "revocation evidence unavailable; re-grant required"
	var marker int
	err := q.QueryRowContext(ctx, `SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = 'schema_migrations'`).Scan(&marker)
	if errors.Is(err, sql.ErrNoRows) {
		return unavailable, nil
	}
	if err != nil {
		return "", err
	}
	var applied string
	err = q.QueryRowContext(ctx, `SELECT applied_at FROM schema_migrations WHERE version = '007_grant_revocations'`).Scan(&applied)
	if errors.Is(err, sql.ErrNoRows) {
		return unavailable, nil
	}
	if err != nil {
		return "", err
	}
	t, err := time.Parse(time.RFC3339Nano, applied)
	if err != nil || created.Before(t) {
		return unavailable, nil
	}
	var found int
	err = q.QueryRowContext(ctx, `SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = 'grant_revocations'`).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return unavailable, nil
	}
	if err != nil {
		return "", err
	}
	err = q.QueryRowContext(ctx, `SELECT 1 FROM grant_revocations WHERE grant_id = ?`, id).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return "grant was revoked on this server; re-grant required", nil
}
