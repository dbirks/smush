package snapshots

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/dbirks/smush/internal/audit"
	"github.com/dbirks/smush/internal/objects"
	"github.com/dbirks/smush/internal/store"
)

// configFormat is the export format tag (G-03: configuration backups are separate from data backups).
const configFormat = "smush-config-export-v1"

// forbiddenConfigCols are column names never exported even if a query above changes: secret material,
// credential hashes, key material, session state and revocation columns (G-03). grants.expires_at
// is allowed through only under its expiresAt alias, so a restore can preserve or fail closed on
// a time limit (RR5-002); every other expiry/revocation column stays out.
var forbiddenConfigCols = []string{
	"password_hash", "token_hash", "csrf_token", "private_key", "private_ref", "public_key",
	"phrase_hash", "device_code_hash", "public_jwk", "jwk_thumbprint", "project_path",
	"secret", "value", "revoked_at", "expires_at", "used_at", "last_poll_at", "session",
}

// credentialNameRe flags JSON keys whose values must never land in a config export. Bare "key" and
// "hash" are deliberately absent: key_id and manifest_hash are public identifiers that a recovery
// operator needs, and their material lives in other, non-exported tables/columns.
var credentialNameRe = regexp.MustCompile(`(?i)(secret|password|passwd|phrase|token|authorization` +
	`|cookie|credential|private|csrf|session|jwk|thumbprint|dpop|api[-_]?key|refresh|audit)`)

// CreateConfig exports the control-plane rows that describe an app as JSON: the app record,
// generation metadata, active grants, app configs and deployments. It deliberately excludes the
// secret store, tokens, signing key material, audit events and revocation state; revoked grants are
// left out entirely so a restore of a config export can never un-revoke anything, and already-
// expired grants are left out so a restore cannot re-grant a lapsed capability (RR5-002). Live
// grants carry their expiry as expiresAt so a time-limited grant stays time-limited.
//
// The rows are read inside one transaction, so the export is a consistent view.
func (s *Service) CreateConfig(ctx context.Context, appID string, by string) (*Snapshot, error) {
	id, err := s.checkApp(ctx, appID)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(by) == "" {
		return nil, errInvalid("snapshots: created_by is required")
	}
	var (
		export  = map[string]any{}
		counts  = map[string]any{}
		omitted = map[string]any{}
	)
	err = store.Tx(ctx, s.db, func(tx *sql.Tx) error {
		apps, err := queryRows(ctx, tx,
			`SELECT id, app_key, slug, display_name, is_launcher, status, created_at, updated_at
			   FROM apps WHERE id = ?`, id)
		if err != nil {
			return err
		}
		gens, err := queryRows(ctx, tx,
			`SELECT id, generation, parent_generation, manifest_json, manifest_hash, signature, key_id,
			        COALESCE(source_object, '') AS source_object, bundle_object,
			        COALESCE(backend_object, '') AS backend_object, created_by, pinned, created_at
			   FROM generations WHERE app_id = ? ORDER BY generation ASC`, id)
		if err != nil {
			return err
		}
		// Only live grants, never their revocation state. The expiry IS exported (as expiresAt)
		// so a restore can preserve a time limit or fail closed (RR5-002); grants that have
		// already expired at export time are left out. The device scope is exported so a restore
		// cannot widen a device-scoped grant to all devices.
		grants, err := queryRows(ctx, tx,
			`SELECT id, capability, decision, constraints, COALESCE(device_id, '') AS device_id,
				   expires_at AS expiresAt, created_by, created_at
			   FROM grants WHERE app_id = ? AND revoked_at IS NULL ORDER BY capability, id`, id)
		if err != nil {
			return err
		}
		var revokedGrants int
		if err := tx.QueryRowContext(ctx,
			`SELECT count(*) FROM grants WHERE app_id = ? AND revoked_at IS NOT NULL`, id).Scan(&revokedGrants); err != nil {
			return fmt.Errorf("snapshots: count revoked grants: %w", err)
		}
		// Drop grants that have already expired: re-granting a lapsed capability is exactly what a
		// restore must not do (RR5-002).
		live := make([]sqlRow, 0, len(grants))
		var expiredGrants int
		for _, g := range grants {
			if exp, ok := g["expiresAt"].(string); ok {
				t, perr := time.Parse(time.RFC3339Nano, exp)
				if perr == nil && !t.After(s.now()) {
					expiredGrants++
					continue
				}
			}
			live = append(live, g)
		}
		grants = live
		configs, err := queryRows(ctx, tx,
			`SELECT id, COALESCE(device_id, '') AS device_id, version, values_json, created_by, created_at
			   FROM app_configs WHERE app_id = ? ORDER BY device_id, version, id`, id)
		if err != nil {
			return err
		}
		deployments, err := queryRows(ctx, tx,
			`SELECT id, device_id, sequence, desired_generation, observed_generation, status, detail,
			        is_rollback, created_by, created_at, updated_at
			   FROM deployments WHERE app_id = ? ORDER BY device_id, sequence`, id)
		if err != nil {
			return err
		}
		export["apps"] = apps
		export["generations"] = gens
		export["grants"] = grants
		export["appConfigs"] = configs
		export["deployments"] = deployments
		counts["apps"] = len(apps)
		counts["generations"] = len(gens)
		counts["grants"] = len(grants)
		counts["appConfigs"] = len(configs)
		counts["deployments"] = len(deployments)
		omitted["grantsSkipped"] = revokedGrants
		omitted["expiredGrantsSkipped"] = expiredGrants
		return nil
	})
	if err != nil {
		return nil, err
	}
	export["format"] = configFormat
	export["appUuid"] = id
	export["exportedAt"] = s.now().UTC().Format(time.RFC3339Nano)
	export["omitted"] = omitted
	// Belt and braces: drop anything credential-shaped that snuck through the column allowlist.
	export = scrubMap(export)

	b, err := json.MarshalIndent(export, "", "  ")
	if err != nil {
		return nil, errInternal("snapshots: config export is not serialisable: %v", err)
	}
	if int64(len(b)) > s.maxObject {
		return nil, errQuota("snapshots: config export is %d bytes, limit %d bytes", len(b), s.maxObject)
	}
	hash, err := s.objs.PutBytes(ctx, b, "application/vnd.smush.config-export+json")
	if err != nil {
		return nil, err
	}
	manifest := map[string]any{
		"kind":        KindConfig,
		"appUuid":     id,
		"format":      configFormat,
		"encrypted":   false,
		"plainHash":   objects.Hash(b),
		"plainSize":   len(b),
		"objectHash":  hash,
		"tables":      counts,
		"createdBy":   by,
		"createdAt":   s.now().UTC().Format(time.RFC3339Nano),
		"consistency": ConsistencyTransactional,
		"notExported": []string{"secrets", "admin_tokens", "admin_sessions", "administrators",
			"device_tokens", "devices", "dpop_jti", "enrollments", "signing_keys", "audit_events",
			"jobs", "outbox_receipts", "snapshots", "grant_revocations", "grants.revoked_at", "pairing_attempts"},
	}
	snapID, err := newID()
	if err != nil {
		return nil, err
	}
	snap := &Snapshot{
		ID: snapID, AppID: id, Kind: KindConfig, ObjectHash: hash,
		Consistency: ConsistencyTransactional, Manifest: manifest, CreatedBy: by, CreatedAt: s.now(),
	}
	if err := s.record(ctx, snap); err != nil {
		return nil, err
	}
	s.auditEvent(ctx, "backup.create", snap.ID, audit.OK, map[string]any{
		"appId": id, "kind": KindConfig, "objects": hash, "tables": counts, "omitted": omitted,
	})
	return snap, nil
}

// ConfigExport reads back a config snapshot's JSON payload.
func (s *Service) ConfigExport(ctx context.Context, snapshotID string) (map[string]any, error) {
	snap, err := s.Get(ctx, snapshotID)
	if err != nil {
		return nil, err
	}
	if snap.Kind != KindConfig {
		return nil, errInvalid("snapshots: backup %s has kind %q, not %q", redactID(snapshotID), snap.Kind, KindConfig)
	}
	raw, err := s.objs.ReadAll(ctx, snap.ObjectHash, s.maxObject)
	if err != nil {
		return nil, err
	}
	if want := strAny(snap.Manifest["plainHash"]); want != "" && want != objects.Hash(raw) {
		return nil, errIncompatible("snapshots: config export hashes %s, manifest says %s", objects.Hash(raw), want)
	}
	var out map[string]any
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	if err := dec.Decode(&out); err != nil {
		return nil, errIncompatible("snapshots: config export is not valid JSON: %v", err)
	}
	return out, nil
}

// sqlRow is one result row keyed by column name.
type sqlRow = map[string]any

// queryRows reads a whole result set into maps, skipping forbidden columns.
func queryRows(ctx context.Context, tx *sql.Tx, q string, args ...any) ([]sqlRow, error) {
	rows, err := tx.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, fmt.Errorf("snapshots: config query: %w", err)
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, fmt.Errorf("snapshots: config columns: %w", err)
	}
	out := make([]sqlRow, 0, 4)
	for rows.Next() {
		raw := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range raw {
			ptrs[i] = &raw[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, fmt.Errorf("snapshots: config scan: %w", err)
		}
		row := make(sqlRow, len(cols))
		for i, c := range cols {
			if forbiddenConfigCol(c) {
				continue
			}
			switch v := raw[i].(type) {
			case nil:
				row[c] = nil
			case []byte:
				row[c] = string(v)
			default:
				row[c] = v
			}
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("snapshots: config rows: %w", err)
	}
	return out, nil
}

func forbiddenConfigCol(col string) bool {
	lower := strings.ToLower(col)
	if credentialNameRe.MatchString(lower) {
		return true
	}
	for _, bad := range forbiddenConfigCols {
		if lower == bad {
			return true
		}
	}
	return false
}

// scrubMap drops credential-shaped keys at any depth. The export is built from a column allowlist, so
// this only ever fires if the queries above change.
func scrubMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		if credentialNameRe.MatchString(k) || forbiddenConfigCol(k) {
			continue
		}
		switch t := v.(type) {
		case []sqlRow:
			items := make([]any, 0, len(t))
			for _, row := range t {
				items = append(items, scrubMap(row))
			}
			out[k] = items
		case map[string]any:
			out[k] = scrubMap(t)
		case []any:
			items := make([]any, 0, len(t))
			for _, el := range t {
				if row, ok := el.(map[string]any); ok {
					items = append(items, scrubMap(row))
					continue
				}
				items = append(items, el)
			}
			out[k] = items
		default:
			out[k] = v
		}
	}
	return out
}
