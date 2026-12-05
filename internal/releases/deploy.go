package releases

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/dbirks/smush/internal/audit"
	"github.com/dbirks/smush/internal/httpx"
	"github.com/google/uuid"
)

// Deployment statuses (B-04). The server owns 'queued'; every other value is
// reported by the device in /device/ack, so the server never claims a bundle is
// healthy unless the device said so.
const (
	DeployQueued      = "queued"
	DeployDownloading = "downloading"
	DeployBlocked     = "blocked"
	DeployActivating  = "activating"
	DeployHealthy     = "healthy"
	DeployFailed      = "failed"
	DeployRolledBack  = "rolled_back"
)

// maxHistory bounds one History call (API-01 page size).
const maxHistory = 100

// migrationApprovalReason is the details.reason carried by the 409 that Deploy answers when a
// storage-schema downgrade arrived without approveMigration (G-02). The problem keeps a code from
// the closed httpx.Code* set (RR35-001): a caller branches on this reason to tell "approve the
// migration and resend" apart from every other CONFLICT, and from a genuine server bug.
const migrationApprovalReason = "migration_approval_required"

// Deployment is one staged generation for one device/app pair. Sequence is the
// anti-replay counter of A-03: strictly increasing per (device, app), never
// reused or lowered — including for rollbacks, which are a NEW sequence pointing
// at an OLDER generation (G-01).
type Deployment struct {
	ID                 string    `json:"id"`
	DeviceID           string    `json:"deviceId"`
	AppID              string    `json:"appId"`
	Sequence           int64     `json:"sequence"`
	DesiredGeneration  int64     `json:"desiredGeneration"`
	ObservedGeneration *int64    `json:"observedGeneration"`
	Status             string    `json:"status"`
	Detail             string    `json:"detail,omitempty"`
	IsRollback         bool      `json:"isRollback"`
	CreatedBy          string    `json:"createdBy"`
	CreatedAt          time.Time `json:"createdAt"`
	UpdatedAt          time.Time `json:"updatedAt"`
}

// Ack is what a device reports for one deployment
// (protocol/schemas/device-ack.v1.json).
type Ack struct {
	AppID              string `json:"appId"`
	Sequence           int64  `json:"sequence"`
	Status             string `json:"status"`
	ObservedGeneration *int64 `json:"observedGeneration,omitempty"`
	Detail             string `json:"detail,omitempty"`
}

// Deployer owns the deployments table: staging a generation to a device and
// recording what that device acknowledged.
type Deployer struct {
	db      *sql.DB
	gens    *Store
	now     func() time.Time
	objects ObjectSource

	// LookupDevice returns a device's platform and status. The api wiring injects
	// internal/devices here; the default reads the devices row directly, because
	// B-04 must compare the manifest target set against the device platform before
	// staging anything.
	LookupDevice func(ctx context.Context, deviceID string) (platform, status string, err error)
}

// NewDeployer returns a Deployer over db that validates generations against gens.
func NewDeployer(db *sql.DB, gens *Store, now func() time.Time) *Deployer {
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	d := &Deployer{db: db, gens: gens, now: now}
	d.LookupDevice = d.lookupDevice
	return d
}

// Deploy stages generation to deviceID for app appID (id, appId or slug) and
// returns the new queued deployment. rollback marks an explicit rollback to an
// older generation (G-01); it still allocates the next sequence.
func (d *Deployer) Deploy(ctx context.Context, deviceID, appID string, generation int64, createdBy string, rollback bool, approveMigration ...bool) (*Deployment, error) {
	if strings.TrimSpace(deviceID) == "" {
		return nil, invalid("deviceId", "deviceId is required")
	}
	if strings.TrimSpace(appID) == "" {
		return nil, invalid("appId", "appId is required")
	}
	if generation < 1 {
		return nil, invalid("generation", "generation must be 1 or greater")
	}
	if strings.TrimSpace(createdBy) == "" {
		return nil, invalid("createdBy", "createdBy is required")
	}

	app, err := lookupApp(ctx, d.db, appID)
	if err != nil {
		return nil, err
	}
	if app.status != "active" {
		return nil, httpx.Errorf(httpx.CodeConflict, "app %s is archived and cannot receive deployments", app.key)
	}
	platform, status, err := d.LookupDevice(ctx, deviceID)
	if err != nil {
		return nil, err
	}
	switch status {
	case "active":
	case "revoked":
		return nil, httpx.Errorf(httpx.CodeForbidden, "device %s is revoked", deviceID)
	default:
		return nil, httpx.Errorf(httpx.CodeIncompatible, "device %s has unknown status %q", deviceID, redactShort(status))
	}

	gen, err := d.gens.Get(ctx, app.uuid, generation)
	if err != nil {
		return nil, err
	}
	var m Manifest
	if err := json.Unmarshal([]byte(gen.ManifestJSON), &m); err != nil {
		return nil, httpx.Errorf(httpx.CodeInternal, "deployment: stored manifest is corrupt: %v", err)
	}
	if d.objects != nil {
		hashes := []string{gen.BundleObject, gen.SourceObject, gen.BackendObject}
		for _, asset := range m.Assets {
			hashes = append(hashes, asset.Hash)
		}
		for _, hash := range hashes {
			if hash == "" {
				continue
			}
			r, _, err := d.objects.Open(ctx, hash)
			if err != nil {
				return nil, httpx.Errorf(httpx.CodeNotFound, "deployment artifact %s unavailable", hash)
			}
			_ = r.Close()
		}
	}
	if !containsString(m.Targets, platform) {
		return nil, httpx.Errorf(httpx.CodeIncompatible, "generation %d does not target %s (targets: %s)",
			generation, platform, strings.Join(m.Targets, ", "))
	}

	// The sequence counter and the insert are one IMMEDIATE transaction, so two
	// admins deploying to the same device/app at the same time cannot both be
	// handed sequence N (A-03 requires one monotonic counter per pair).
	conn, err := d.db.Conn(ctx)
	if err != nil {
		return nil, httpx.Errorf(httpx.CodeInternal, "deployment: %v", err)
	}
	defer conn.Close()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return nil, httpx.Errorf(httpx.CodeInternal, "deployment: %v", err)
	}
	defer tx.Rollback()
	// Acquire the SQLite write lock before reading the current deployment.
	if _, err := tx.ExecContext(ctx, `UPDATE apps SET updated_at = updated_at WHERE id = ?`, app.uuid); err != nil {
		return nil, httpx.Errorf(httpx.CodeInternal, "deployment: lock: %v", err)
	}

	var maxSeq int64
	if err := tx.QueryRowContext(ctx,
		`SELECT COALESCE(MAX(sequence), 0) FROM deployments WHERE device_id = ? AND app_id = ?`,
		deviceID, app.uuid).Scan(&maxSeq); err != nil {
		return nil, httpx.Errorf(httpx.CodeInternal, "deployment: sequence: %v", err)
	}
	var want int64
	if maxSeq > 0 {
		err := tx.QueryRowContext(ctx, `SELECT desired_generation FROM deployments WHERE device_id = ? AND app_id = ? ORDER BY sequence DESC LIMIT 1`, deviceID, app.uuid).Scan(&want)
		if err != nil {
			return nil, httpx.Errorf(httpx.CodeInternal, "deployment: current state: %v", err)
		}
	}
	if rollback {
		err := tx.QueryRowContext(ctx,
			`SELECT desired_generation FROM deployments WHERE device_id = ? AND app_id = ?
			   ORDER BY sequence DESC LIMIT 1`, deviceID, app.uuid).Scan(&want)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return nil, httpx.Errorf(httpx.CodeNotFound, "device %s has no deployment of app %s to roll back", deviceID, app.key)
		case err != nil:
			return nil, httpx.Errorf(httpx.CodeInternal, "deployment: current state: %v", err)
		case generation >= want:
			return nil, httpx.Errorf(httpx.CodeInvalidArgument,
				"rollback target generation %d is not older than the deployed generation %d", generation, want)
		}
	}

	if maxSeq > 0 {
		var previousJSON string
		if err := tx.QueryRowContext(ctx, `SELECT manifest_json FROM generations WHERE app_id = ? AND generation = ?`, app.uuid, want).Scan(&previousJSON); err != nil {
			return nil, httpx.Errorf(httpx.CodeInternal, "deployment: previous manifest: %v", err)
		}
		var previous Manifest
		if err := json.Unmarshal([]byte(previousJSON), &previous); err != nil {
			return nil, httpx.Errorf(httpx.CodeInternal, "deployment: stored manifest is corrupt: %v", err)
		}
		if m.StorageSchemaVersion < previous.StorageSchemaVersion {
			// The approval is per (device, app, generation), so the record of it names the
			// device: two devices approved for the same downgrade are otherwise identical
			// rows. The same map is the 409's client details, where the echo is harmless.
			details := map[string]any{"device": deviceID, "from": want, "to": generation, "reason": migrationApprovalReason, "migrations": map[string]int{"fromSchemaVersion": previous.StorageSchemaVersion, "toSchemaVersion": m.StorageSchemaVersion}}
			if len(approveMigration) == 0 || !approveMigration[0] {
				// CONFLICT renders 409 through httpx.Status, so no bespoke rendering is needed here.
				p := httpx.Errorf(httpx.CodeConflict, "migration approval is required")
				p.Details = details
				return nil, p
			}
			event := audit.Event{ActorKind: string(httpx.ActorAdmin), ActorID: createdBy, Action: "deployment.migration_approved", Target: app.uuid, Outcome: audit.OK, Context: details}
			if err := audit.New(d.db, d.now).RecordTx(ctx, tx, event); err != nil {
				return nil, httpx.Errorf(httpx.CodeInternal, "deployment: audit: %v", err)
			}
		}
	}

	id, err := newID()
	if err != nil {
		return nil, err
	}
	stamp := formatTime(d.now())
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO deployments (id, device_id, app_id, sequence, desired_generation, observed_generation,
		   status, detail, is_rollback, created_by, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, NULL, ?, NULL, ?, ?, ?, ?)`,
		id, deviceID, app.uuid, maxSeq+1, generation, DeployQueued, boolInt(rollback), createdBy, stamp, stamp); err != nil {
		return nil, httpx.Errorf(httpx.CodeInternal, "deployment insert: %v", err)
	}
	// apps is the registry's table; touching updated_at is the single write
	// releases makes to it, inside this transaction.
	if _, err := tx.ExecContext(ctx, `UPDATE apps SET updated_at = ? WHERE id = ?`, stamp, app.uuid); err != nil {
		return nil, httpx.Errorf(httpx.CodeInternal, "deployment: touch app: %v", err)
	}
	// G-01 / spec:181: a deployment — and especially a rollback, which re-publishes older code —
	// is journalled with the row that records it, inside this transaction. Context is the pointer
	// (device, generation, sequence) plus the flags, never a payload.
	deployAction := "deployment.create"
	if rollback {
		deployAction = "deployment.rollback"
	}
	if e := audit.AdminTx(ctx, d.db, d.now, tx, deployAction, app.uuid, audit.OK, map[string]any{
		"deviceId": deviceID, "generation": generation, "sequence": maxSeq + 1,
		"rollback": rollback, "createdBy": createdBy,
	}); e != nil {
		return nil, httpx.Errorf(httpx.CodeInternal, "deployment: audit: %v", e)
	}
	if err := tx.Commit(); err != nil {
		return nil, httpx.Errorf(httpx.CodeInternal, "deployment commit: %v", err)
	}
	return d.GetBySequence(ctx, deviceID, app.uuid, maxSeq+1)
}

// Rollback re-deploys an OLDER generation under a new, higher sequence (G-01).
// Rolling forward to the newest generation is not a rollback and is rejected.
func (d *Deployer) Rollback(ctx context.Context, deviceID, appID string, generation int64, createdBy string) (*Deployment, error) {
	return d.Deploy(ctx, deviceID, appID, generation, createdBy, true)
}

// GetBySequence returns one deployment of one device/app pair.
func (d *Deployer) GetBySequence(ctx context.Context, deviceID, appID string, sequence int64) (*Deployment, error) {
	app, err := lookupApp(ctx, d.db, appID)
	if err != nil {
		return nil, err
	}
	row := d.db.QueryRowContext(ctx, deploymentSelect+` WHERE device_id = ? AND app_id = ? AND sequence = ?`,
		deviceID, app.uuid, sequence)
	dep, err := scanDeployment(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, httpx.Errorf(httpx.CodeNotFound, "device %s has no deployment sequence %d of app %s",
			deviceID, sequence, app.key)
	}
	if err != nil {
		return nil, err
	}
	return dep, nil
}

// Status returns the highest-sequence deployment for a device/app pair — what
// that device is being asked to run right now.
func (d *Deployer) Status(ctx context.Context, deviceID, appID string) (*Deployment, error) {
	app, err := lookupApp(ctx, d.db, appID)
	if err != nil {
		return nil, err
	}
	row := d.db.QueryRowContext(ctx, deploymentSelect+` WHERE device_id = ? AND app_id = ?
		 ORDER BY sequence DESC LIMIT 1`, deviceID, app.uuid)
	dep, err := scanDeployment(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, httpx.Errorf(httpx.CodeNotFound, "device %s has no deployment of app %s", deviceID, app.key)
	}
	if err != nil {
		return nil, err
	}
	return dep, nil
}

// PreviousHealthy returns the newest deployment this device acked healthy, which
// is the release the client falls back to locally (G-02).
func (d *Deployer) PreviousHealthy(ctx context.Context, deviceID, appID string) (*Deployment, error) {
	app, err := lookupApp(ctx, d.db, appID)
	if err != nil {
		return nil, err
	}
	row := d.db.QueryRowContext(ctx, deploymentSelect+` WHERE device_id = ? AND app_id = ? AND status = ?
		 ORDER BY sequence DESC LIMIT 1`, deviceID, app.uuid, DeployHealthy)
	dep, err := scanDeployment(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, httpx.Errorf(httpx.CodeNotFound, "device %s has no healthy deployment of app %s", deviceID, app.key)
	}
	if err != nil {
		return nil, err
	}
	return dep, nil
}

// History returns a device/app pair's deployments, newest sequence first. An
// empty deviceID lists every device for that app.
func (d *Deployer) History(ctx context.Context, appID string, deviceID string, limit int) ([]Deployment, error) {
	app, err := lookupApp(ctx, d.db, appID)
	if err != nil {
		return nil, err
	}
	if limit <= 0 || limit > maxHistory {
		limit = 50
	}
	q := deploymentSelect + ` WHERE app_id = ?`
	args := []any{app.uuid}
	if deviceID != "" {
		q += ` AND device_id = ?`
		args = append(args, deviceID)
	}
	q += ` ORDER BY sequence DESC, created_at DESC LIMIT ?`
	args = append(args, limit)
	rows, err := d.db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, httpx.Errorf(httpx.CodeInternal, "deployments: %v", err)
	}
	defer rows.Close()
	var out []Deployment
	for rows.Next() {
		dep, err := scanDeployment(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *dep)
	}
	if err := rows.Err(); err != nil {
		return nil, httpx.Errorf(httpx.CodeInternal, "deployments: %v", err)
	}
	return out, nil
}

// Ack records what the device observed. a.Sequence must be the device's current
// sequence for that app: an ack for an older sequence answers an instruction the
// server already superseded, so it is stored verbatim on its own row and answered
// STALE_REVISION instead of moving the live state (A-03 replay protection).
func (d *Deployer) Ack(ctx context.Context, deviceID string, a Ack) (*Deployment, error) {
	if strings.TrimSpace(deviceID) == "" {
		return nil, invalid("deviceId", "deviceId is required")
	}
	if err := validateAck(&a); err != nil {
		return nil, err
	}
	app, err := lookupApp(ctx, d.db, a.AppID)
	if err != nil {
		return nil, err
	}

	conn, err := d.db.Conn(ctx)
	if err != nil {
		return nil, httpx.Errorf(httpx.CodeInternal, "ack: %v", err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return nil, httpx.Errorf(httpx.CodeInternal, "ack: %v", err)
	}
	committed := false
	defer func() {
		if !committed {
			_, _ = conn.ExecContext(context.WithoutCancel(ctx), "ROLLBACK")
		}
	}()

	cur, err := scanDeploymentRow(ctx, conn, deviceID, app.uuid, a.Sequence)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, httpx.Errorf(httpx.CodeNotFound, "device %s has no deployment sequence %d of app %s",
			deviceID, a.Sequence, app.key)
	}
	if err != nil {
		return nil, err
	}
	var liveSeq int64
	if err := conn.QueryRowContext(ctx,
		`SELECT MAX(sequence) FROM deployments WHERE device_id = ? AND app_id = ?`, deviceID, app.uuid).
		Scan(&liveSeq); err != nil {
		return nil, httpx.Errorf(httpx.CodeInternal, "ack: current sequence: %v", err)
	}

	if cur.Sequence != liveSeq {
		note := "stale ack " + a.Status + " at sequence " + strconv.FormatInt(a.Sequence, 10) +
			"; current sequence " + strconv.FormatInt(liveSeq, 10) + detailSuffix(a.Detail)
		if _, err := conn.ExecContext(ctx, `UPDATE deployments SET detail = ? WHERE id = ?`,
			truncate(note, 512), cur.ID); err != nil {
			return nil, httpx.Errorf(httpx.CodeInternal, "ack: record stale: %v", err)
		}
		if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
			return nil, httpx.Errorf(httpx.CodeInternal, "ack: %v", err)
		}
		committed = true
		return nil, httpx.Errorf(httpx.CodeStaleRevision,
			"sequence %d is not current for app %s on this device (current is %d)", a.Sequence, app.key, liveSeq)
	}

	if err := checkTransition(cur.Status, a); err != nil {
		return nil, err
	}
	observed := cur.ObservedGeneration
	if a.ObservedGeneration != nil {
		observed = a.ObservedGeneration
	}
	if a.Status == DeployHealthy {
		if a.ObservedGeneration == nil {
			return nil, invalid("observedGeneration", "a healthy ack must report the observed generation")
		}
		if *a.ObservedGeneration != cur.DesiredGeneration {
			return nil, httpx.Errorf(httpx.CodeIncompatible,
				"device reported healthy on generation %d but generation %d was staged",
				*a.ObservedGeneration, cur.DesiredGeneration)
		}
	}
	if _, err := conn.ExecContext(ctx,
		`UPDATE deployments SET status = ?, observed_generation = ?, detail = ?, updated_at = ? WHERE id = ?`,
		a.Status, nullInt64(observed), truncate(a.Detail, 512), formatTime(d.now()), cur.ID); err != nil {
		return nil, httpx.Errorf(httpx.CodeInternal, "ack: update: %v", err)
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return nil, httpx.Errorf(httpx.CodeInternal, "ack: %v", err)
	}
	committed = true
	return d.GetBySequence(ctx, deviceID, app.uuid, cur.Sequence)
}

// validateAck checks the parts of device-ack.v1.json the handler enforces in Go.
// maxSafeInt is the JSON-safe integer ceiling (2^53-1) used by the numeric
// bounds of device-ack.v1.json.
const maxSafeInt = int64(9007199254740991)

// maxDetailLen is the device-ack.v1.json maxLength for detail.
const maxDetailLen = 512

// validateAck checks the request against every bound of
// protocol/schemas/device-ack.v1.json (M6-002); the additional healthy and
// rollback rules are enforced by Ack and checkTransition.
func validateAck(a *Ack) error {
	if strings.TrimSpace(a.AppID) == "" {
		return invalid("appUuid", "appUuid is required")
	}
	if _, err := uuid.Parse(a.AppID); err != nil || !canonicalUUIDRe.MatchString(a.AppID) {
		// device-ack.v1.json says format uuid, i.e. the canonical hyphenated form;
		// uuid.Parse alone would also accept {…}, urn:uuid:… and hyphen-free hex.
		return invalid("appUuid", "appUuid must be a UUID exactly as reported by /device/sync")
	}
	if a.Sequence < 1 {
		return invalid("sequence", "sequence must be 1 or greater")
	}
	if a.Sequence > maxSafeInt {
		return invalid("sequence", "sequence exceeds the wire bound %d", maxSafeInt)
	}
	switch a.Status {
	case DeployDownloading, DeployBlocked, DeployActivating, DeployHealthy, DeployFailed, DeployRolledBack:
	default:
		return invalid("status", "unknown ack status %q", redactShort(a.Status))
	}
	if a.ObservedGeneration != nil {
		if *a.ObservedGeneration < 1 {
			return invalid("observedGeneration", "observedGeneration must be 1 or greater")
		}
		if *a.ObservedGeneration > maxSafeInt {
			return invalid("observedGeneration", "observedGeneration exceeds the wire bound %d", maxSafeInt)
		}
	}
	if utf8.RuneCountInString(a.Detail) > maxDetailLen {
		return invalid("detail", "detail exceeds %d characters", maxDetailLen)
	}
	if a.Status == DeployRolledBack && strings.TrimSpace(a.Detail) == "" {
		// G-02: a device that fell back locally must say why, always — even when the
		// transition itself would be legal.
		return invalid("detail", "a rolled_back ack must explain the local fallback")
	}
	return nil
}

// checkTransition enforces the B-04 state machine: queued → downloading →
// activating → healthy|failed; a live state may report blocked or failed;
// healthy/failed may move to rolled_back when the device fell back to its
// last-known-good release locally (G-02), which it must explain in detail.
// Repeating the current status is idempotent so a retried ack does not lose the
// observation.
func checkTransition(from string, a Ack) error {
	to := a.Status
	if from == to {
		return nil
	}
	var allowed bool
	switch from {
	case DeployQueued:
		allowed = to == DeployDownloading || to == DeployBlocked || to == DeployFailed
	case DeployDownloading:
		allowed = to == DeployActivating || to == DeployBlocked || to == DeployFailed
	case DeployActivating:
		allowed = to == DeployHealthy || to == DeployFailed || to == DeployBlocked
	case DeployBlocked:
		allowed = to == DeployDownloading || to == DeployFailed || to == DeployRolledBack
	case DeployHealthy, DeployFailed:
		allowed = to == DeployRolledBack
	case DeployRolledBack:
		allowed = false
	default:
		return httpx.Errorf(httpx.CodeInternal, "deployment is in unknown status %q", redactShort(from))
	}
	if !allowed {
		problem := httpx.Errorf(httpx.CodeConflict, "deployment cannot move from %s to %s", from, to)
		problem.Details = map[string]any{"currentStatus": from}
		return problem
	}
	return nil
}

// lookupDevice is the default device reader. internal/devices owns that table and
// the api wiring replaces this hook with its Service.
func (d *Deployer) lookupDevice(ctx context.Context, deviceID string) (string, string, error) {
	var platform, status string
	err := d.db.QueryRowContext(ctx, `SELECT platform, status FROM devices WHERE id = ?`, deviceID).Scan(&platform, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", httpx.Errorf(httpx.CodeNotFound, "unknown device %s", deviceID)
	}
	if err != nil {
		return "", "", httpx.Errorf(httpx.CodeInternal, "deployment: device lookup: %v", err)
	}
	if platform == "" {
		return "", "", httpx.Errorf(httpx.CodeIncompatible, "device %s has no platform record", deviceID)
	}
	return platform, status, nil
}

type appRow struct {
	uuid, key, slug, name, status string
}

func lookupApp(ctx context.Context, db *sql.DB, idOrKeyOrSlug string) (*appRow, error) {
	row := db.QueryRowContext(ctx,
		`SELECT id, app_key, slug, display_name, status FROM apps WHERE id = ? OR app_key = ? OR slug = ?`,
		idOrKeyOrSlug, idOrKeyOrSlug, idOrKeyOrSlug)
	var a appRow
	if err := row.Scan(&a.uuid, &a.key, &a.slug, &a.name, &a.status); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, httpx.Errorf(httpx.CodeNotFound, "unknown app %q", redactShort(idOrKeyOrSlug))
		}
		return nil, httpx.Errorf(httpx.CodeInternal, "deployment: app lookup: %v", err)
	}
	return &a, nil
}

const deploymentSelect = `SELECT id, device_id, app_id, sequence, desired_generation, observed_generation,
	status, COALESCE(detail, ''), is_rollback, created_by, created_at, updated_at FROM deployments`

func scanDeployment(row scanner) (*Deployment, error) {
	var d Deployment
	if err := scanInto(row, &d); err != nil {
		return nil, err
	}
	return &d, nil
}

func scanDeploymentRow(ctx context.Context, q *sql.Conn, deviceID, appUUID string, sequence int64) (*Deployment, error) {
	row := q.QueryRowContext(ctx, deploymentSelect+` WHERE device_id = ? AND app_id = ? AND sequence = ?`,
		deviceID, appUUID, sequence)
	return scanDeployment(row)
}

func scanInto(row scanner, d *Deployment) error {
	var (
		obs      sql.NullInt64
		rollback int
		created  string
		updated  string
	)
	err := row.Scan(&d.ID, &d.DeviceID, &d.AppID, &d.Sequence, &d.DesiredGeneration, &obs,
		&d.Status, &d.Detail, &rollback, &d.CreatedBy, &created, &updated)
	if err != nil {
		return err
	}
	if obs.Valid {
		v := obs.Int64
		d.ObservedGeneration = &v
	}
	d.IsRollback = rollback != 0
	d.CreatedAt = parseTime(created)
	d.UpdatedAt = parseTime(updated)
	return nil
}

func containsString(hay []string, needle string) bool {
	for _, s := range hay {
		if s == needle {
			return true
		}
	}
	return false
}

func detailSuffix(detail string) string {
	if strings.TrimSpace(detail) == "" {
		return ""
	}
	return ": " + truncate(strings.ReplaceAll(detail, "\n", " "), 240)
}

func redactShort(s string) string {
	if len(s) <= 80 {
		return s
	}
	return s[:77] + "..."
}
