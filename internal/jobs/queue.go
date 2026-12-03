// Package jobs implements the durable SQLite job queue (J-01): idempotent submit,
// atomic lease-based claiming, heartbeats, cooperative cancellation, bounded retries
// with jittered backoff and ambiguous-outcome handling. Delivery is at-least-once:
// jobs whose lease expired too many times become unknown_outcome and are never
// replayed automatically because the side effect may already have happened.
package jobs

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strings"
	"time"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/google/uuid"
)

// State is a job state; the values match the CHECK constraint on the jobs table.
type State string

// Job states.
const (
	StateQueued          State = "queued"
	StateRunning         State = "running"
	StateSucceeded       State = "succeeded"
	StateFailed          State = "failed"
	StateCancelRequested State = "cancel_requested"
	StateCancelled       State = "cancelled"
	StateUnknownOutcome  State = "unknown_outcome"
)

// Defaults and hard limits.
const (
	DefaultMaxAttempts  = 3
	DefaultTimeoutMs    = 60000
	MaxMaxAttempts      = 100
	MaxTimeoutMs        = 3600000
	MaxPayloadBytes     = 256 * 1024
	backoffBase         = 2 * time.Second
	backoffCap          = 5 * time.Minute
	defaultClaimBatch   = 10
	errUniqueJobKeyLike = "unique constraint failed"
)

var jobTypeRe = regexp.MustCompile(`^[a-z][a-z0-9_.-]{0,63}$`)

// timeLayout is a fixed-width RFC 3339 layout (microseconds, always present) so that
// TEXT comparison and ordering in SQLite is identical to chronological ordering.
const timeLayout = "2006-01-02T15:04:05.000000Z07:00"

func fmtTime(t time.Time) string { return t.UTC().Format(timeLayout) }

func parseTime(s string) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	for _, layout := range []string{timeLayout, time.RFC3339Nano, time.RFC3339} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("unparsable time %q", s)
}

// Job is one queued unit of durable server-side work.
type Job struct {
	ID             string
	AppID          string
	DeviceID       string
	Generation     int64
	Type           string
	IdempotencyKey string
	Payload        json.RawMessage
	State          State
	Attempt        int
	MaxAttempts    int
	TimeoutMs      int
	ScheduledAt    time.Time
	CreatedAt      time.Time
	UpdatedAt      time.Time
	FinishedAt     *time.Time
	Result         json.RawMessage
	ResultObject   string
	Error          *httpx.Problem

	leaseOwner     sql.NullString
	leaseExpiresAt sql.NullString
}

// leased reports whether owner currently holds the lease on j.
func (j *Job) leased(owner string) bool {
	return j.leaseOwner.Valid && j.leaseOwner.String == owner
}

// SubmitRequest is the input to Queue.Submit.
type SubmitRequest struct {
	AppID          string
	DeviceID       string
	Generation     int64
	Type           string
	IdempotencyKey string
	Payload        json.RawMessage
	MaxAttempts    int
	TimeoutMs      int
	ScheduledAt    *time.Time
}

const jobCols = `id, app_id, device_id, generation, type, idempotency_key, payload_json, state, attempt,
	max_attempts, timeout_ms, lease_owner, lease_expires_at, scheduled_at, result_json, result_object,
	error_json, created_at, updated_at, finished_at`

const jobSelect = `SELECT ` + jobCols + ` FROM jobs`

type scannable interface{ Scan(dest ...any) error }

func scanJob(row scannable) (*Job, error) {
	var (
		j            Job
		deviceID     sql.NullString
		generation   sql.NullInt64
		payload      string
		resultJSON   sql.NullString
		resultObject sql.NullString
		errorJSON    sql.NullString
		scheduledAt  string
		createdAt    string
		updatedAt    string
		finishedAt   sql.NullString
		leaseExpires sql.NullString
		state        string
	)
	err := row.Scan(&j.ID, &j.AppID, &deviceID, &generation, &j.Type, &j.IdempotencyKey, &payload, &state,
		&j.Attempt, &j.MaxAttempts, &j.TimeoutMs, &j.leaseOwner, &leaseExpires, &scheduledAt, &resultJSON,
		&resultObject, &errorJSON, &createdAt, &updatedAt, &finishedAt)
	if err != nil {
		return nil, err
	}
	j.DeviceID = deviceID.String
	if generation.Valid {
		j.Generation = generation.Int64
	}
	j.State = State(state)
	j.Payload = json.RawMessage(payload)
	j.leaseExpiresAt = leaseExpires
	if resultJSON.Valid {
		j.Result = json.RawMessage(resultJSON.String)
	}
	j.ResultObject = resultObject.String
	if errorJSON.Valid {
		var p httpx.Problem
		if err := json.Unmarshal([]byte(errorJSON.String), &p); err == nil {
			j.Error = &p
		}
	}
	for _, tt := range []struct {
		s string
		t *time.Time
	}{{scheduledAt, &j.ScheduledAt}, {createdAt, &j.CreatedAt}, {updatedAt, &j.UpdatedAt}} {
		v, err := parseTime(tt.s)
		if err != nil {
			return nil, err
		}
		*tt.t = v
	}
	if finishedAt.Valid {
		v, err := parseTime(finishedAt.String)
		if err != nil {
			return nil, err
		}
		j.FinishedAt = &v
	}
	return &j, nil
}

// knownState reports whether s is one of the job states clients may filter on.
func knownState(s State) bool {
	switch s {
	case StateQueued, StateRunning, StateSucceeded, StateFailed, StateCancelRequested, StateCancelled,
		StateUnknownOutcome:
		return true
	}
	return false
}

// Queue is a durable job queue over the shared control SQLite database.
type Queue struct {
	db  *sql.DB
	now func() time.Time
	rnd func() float64
}

// NewQueue returns a queue using db and the clock now. Jitter uses a
// crypto-random source unless replaced with SetRand.
func NewQueue(db *sql.DB, now func() time.Time) *Queue {
	if now == nil {
		now = time.Now
	}
	return &Queue{db: db, now: now, rnd: cryptoFloat}
}

// SetRand replaces the jitter source (used by tests to make backoff deterministic).
func (q *Queue) SetRand(f func() float64) {
	if f != nil {
		q.rnd = f
	}
}

// newID returns a UUIDv7 string id for a new job.
func newID() string {
	if u, err := uuid.NewV7(); err == nil {
		return u.String()
	}
	return uuid.New().String()
}

// cryptoFloat returns a uniform float64 in [0,1) from crypto/rand.
func cryptoFloat() float64 {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return 0.5
	}
	return float64(binary.LittleEndian.Uint64(b[:])>>11) / float64(1<<53)
}

// hashPayload returns the hex sha256 of the JSON-compacted payload.
func hashPayload(p json.RawMessage) (hash string, compact []byte, err error) {
	if len(p) == 0 {
		compact = []byte("{}")
	} else {
		var buf bytes.Buffer
		if err := json.Compact(&buf, p); err != nil {
			return "", nil, httpx.Errorf(httpx.CodeInvalidArgument, "payload must be valid JSON: %v", err)
		}
		compact = buf.Bytes()
	}
	sum := sha256.Sum256(compact)
	return hex.EncodeToString(sum[:]), compact, nil
}

// Submit enqueues a job, idempotently per (app_id, device_id, idempotency_key).
// Same key with the same payload hash returns the existing job (created=false);
// same key with a different payload is a CONFLICT.
func (q *Queue) Submit(ctx context.Context, r SubmitRequest) (*Job, bool, error) {
	if r.AppID == "" {
		return nil, false, httpx.Errorf(httpx.CodeInvalidArgument, "appId is required")
	}
	if !jobTypeRe.MatchString(r.Type) {
		return nil, false, httpx.Errorf(httpx.CodeInvalidArgument,
			"job type must match ^[a-z][a-z0-9_.-]{0,63}$")
	}
	if r.IdempotencyKey == "" {
		return nil, false, httpx.Errorf(httpx.CodeInvalidArgument, "idempotencyKey is required")
	}
	if len(r.Payload) > MaxPayloadBytes {
		return nil, false, httpx.Errorf(httpx.CodeQuota, "payload exceeds %d bytes", MaxPayloadBytes)
	}
	hash, compact, err := hashPayload(r.Payload)
	if err != nil {
		return nil, false, err
	}
	if len(compact) > MaxPayloadBytes {
		return nil, false, httpx.Errorf(httpx.CodeQuota, "payload exceeds %d bytes", MaxPayloadBytes)
	}
	maxAttempts := r.MaxAttempts
	switch {
	case maxAttempts == 0:
		maxAttempts = DefaultMaxAttempts
	case maxAttempts < 0 || maxAttempts > MaxMaxAttempts:
		return nil, false, httpx.Errorf(httpx.CodeInvalidArgument, "maxAttempts must be 1..%d", MaxMaxAttempts)
	}
	timeoutMs := r.TimeoutMs
	switch {
	case timeoutMs == 0:
		timeoutMs = DefaultTimeoutMs
	case timeoutMs < 0 || timeoutMs > MaxTimeoutMs:
		return nil, false, httpx.Errorf(httpx.CodeInvalidArgument, "timeoutMs must be 1..%d", MaxTimeoutMs)
	}

	now := q.now().UTC()
	scheduled := now
	if r.ScheduledAt != nil {
		scheduled = r.ScheduledAt.UTC()
	}
	if existing, ok, err := q.lookupIdempotent(ctx, r.AppID, r.DeviceID, r.IdempotencyKey); err != nil {
		return nil, false, err
	} else if ok {
		return existing, false, q.samePayloadOrConflict(ctx, existing, hash)
	}

	id := newID()
	gen := any(nil)
	if r.Generation != 0 {
		gen = r.Generation
	}
	res, err := q.db.ExecContext(ctx,
		`INSERT INTO jobs (id, app_id, device_id, generation, type, idempotency_key, payload_hash, payload_json,
			state, attempt, max_attempts, timeout_ms, scheduled_at, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 0, ?, ?, ?, ?, ?)`,
		id, r.AppID, r.DeviceID, gen, r.Type, r.IdempotencyKey, hash, string(compact),
		string(StateQueued), maxAttempts, timeoutMs, fmtTime(scheduled), fmtTime(now), fmtTime(now))
	if err != nil {
		if isUniqueViolation(err) {
			existing, ok, lerr := q.lookupIdempotent(ctx, r.AppID, r.DeviceID, r.IdempotencyKey)
			if lerr != nil {
				return nil, false, lerr
			}
			if !ok {
				return nil, false, httpx.Errorf(httpx.CodeInternal, "job insert conflict")
			}
			return existing, false, q.samePayloadOrConflict(ctx, existing, hash)
		}
		if isForeignKeyViolation(err) {
			return nil, false, httpx.Errorf(httpx.CodeNotFound, "unknown app %q", r.AppID)
		}
		return nil, false, err
	}
	_ = res
	job, err := q.Get(ctx, r.AppID, id)
	if err != nil {
		return nil, false, err
	}
	return job, true, nil
}

func isUniqueViolation(err error) bool {
	s := strings.ToLower(err.Error())
	return strings.Contains(s, errUniqueJobKeyLike) || strings.Contains(s, "constraint failed: unique")
}

func isForeignKeyViolation(err error) bool {
	return strings.Contains(strings.ToLower(err.Error()), "foreign key")
}

func (q *Queue) samePayloadOrConflict(ctx context.Context, j *Job, hash string) error {
	var got string
	err := q.db.QueryRowContext(ctx, `SELECT payload_hash FROM jobs WHERE id = ?`, j.ID).Scan(&got)
	if err != nil {
		return err
	}
	if got != hash {
		return httpx.Errorf(httpx.CodeConflict,
			"idempotency key %q already used with a different payload", j.IdempotencyKey)
	}
	return nil
}

func (q *Queue) lookupIdempotent(ctx context.Context, appID, deviceID, key string) (*Job, bool, error) {
	row := q.db.QueryRowContext(ctx, jobSelect+` WHERE app_id = ? AND device_id = ? AND idempotency_key = ?`,
		appID, deviceID, key)
	j, err := scanJob(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return j, true, nil
}

// Get returns a job scoped to appID; another app's job is NOT_FOUND.
func (q *Queue) Get(ctx context.Context, appID, id string) (*Job, error) {
	j, err := scanJob(q.db.QueryRowContext(ctx, jobSelect+` WHERE id = ? AND app_id = ?`, id, appID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, httpx.Errorf(httpx.CodeNotFound, "job %q not found", id)
	}
	if err != nil {
		return nil, err
	}
	return j, nil
}

// List returns jobs for appID, newest first, optionally filtered by state.
func (q *Queue) List(ctx context.Context, appID string, state State, limit int) ([]Job, error) {
	if limit <= 0 {
		limit = 50
	}
	if limit > 100 {
		limit = 100
	}
	qry := jobSelect + ` WHERE app_id = ?`
	args := []any{appID}
	if state != "" {
		qry += ` AND state = ?`
		args = append(args, string(state))
	}
	qry += ` ORDER BY created_at DESC, id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := q.db.QueryContext(ctx, qry, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Job
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *j)
	}
	return out, rows.Err()
}

// Terminal reports whether no further attempt will happen for this state.
func (s State) Terminal() bool {
	switch s {
	case StateSucceeded, StateFailed, StateCancelled, StateUnknownOutcome:
		return true
	}
	return false
}

// Cancel requests cancellation. queued → cancelled immediately; running →
// cancel_requested (the worker observes it on its next heartbeat); terminal → no-op.
func (q *Queue) Cancel(ctx context.Context, appID, id string) (*Job, error) {
	j, err := q.Get(ctx, appID, id)
	if err != nil {
		return nil, err
	}
	if j.State.Terminal() {
		return j, nil
	}
	now := fmtTime(q.now())
	switch j.State {
	case StateQueued:
		if _, err := q.db.ExecContext(ctx,
			`UPDATE jobs SET state = ?, finished_at = ?, updated_at = ?, lease_owner = NULL, lease_expires_at = NULL
			 WHERE id = ? AND state = ?`,
			string(StateCancelled), now, now, id, string(StateQueued)); err != nil {
			return nil, err
		}
	case StateRunning, StateCancelRequested:
		if _, err := q.db.ExecContext(ctx,
			`UPDATE jobs SET state = ?, updated_at = ? WHERE id = ? AND state IN (?, ?)`,
			string(StateCancelRequested), now, id, string(StateRunning), string(StateCancelRequested)); err != nil {
			return nil, err
		}
	}
	return q.Get(ctx, appID, id)
}

// dueWhere selects claimable rows: queued and due, or leased work whose lease expired.
const dueWhere = `(state = 'queued' AND scheduled_at <= ?)
	OR (state IN ('running','cancel_requested') AND lease_expires_at IS NOT NULL AND lease_expires_at <= ?)`

// ambiguousWhen is true for reclaimed leases whose next attempt would exceed max_attempts.
const ambiguousWhen = `state IN ('running','cancel_requested') AND attempt + 1 > max_attempts`

// Claim atomically leases up to n jobs to owner and returns them. Expired leases are
// reclaimed and their attempt counter advances; a reclaimed job that would exceed
// max_attempts becomes unknown_outcome instead of being replayed.
func (q *Queue) Claim(ctx context.Context, owner string, n int, lease time.Duration) ([]Job, error) {
	if owner == "" {
		return nil, httpx.Errorf(httpx.CodeInvalidArgument, "owner is required")
	}
	if n <= 0 {
		n = defaultClaimBatch
	}
	if n > 100 {
		n = 100
	}
	if lease <= 0 {
		lease = 30 * time.Second
	}
	now := q.now().UTC()
	expiry := fmtTime(now.Add(lease))
	var out []Job
	unknown := 0
	err := q.tx(ctx, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx,
			`UPDATE jobs SET
				state = CASE WHEN `+ambiguousWhen+` THEN 'unknown_outcome' ELSE 'running' END,
				attempt = attempt + 1,
				lease_owner = CASE WHEN `+ambiguousWhen+` THEN NULL ELSE ? END,
				lease_expires_at = CASE WHEN `+ambiguousWhen+` THEN NULL ELSE ? END,
				updated_at = ?,
				finished_at = CASE WHEN `+ambiguousWhen+` THEN ? ELSE NULL END,
				error_json = CASE WHEN `+ambiguousWhen+` THEN ? ELSE error_json END
			 WHERE id IN (SELECT id FROM jobs WHERE `+dueWhere+` ORDER BY scheduled_at ASC, id ASC LIMIT ?)
			 RETURNING `+jobCols,
			owner, expiry, fmtTime(now), fmtTime(now), leaseExpiredErrorJSON,
			fmtTime(now), fmtTime(now), n)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			j, err := scanJob(rows)
			if err != nil {
				return err
			}
			if j.State == StateUnknownOutcome {
				// Ambiguous outcome: never replayed automatically, omitted from the lease batch.
				unknown++
				continue
			}
			out = append(out, *j)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if len(out) == 0 && unknown == 0 {
			return errRollback
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// leaseExpiredErrorJSON is stored on jobs promoted to unknown_outcome.
var leaseExpiredErrorJSON = func() string {
	b, _ := json.Marshal(&httpx.Problem{
		Code:      httpx.CodeTimeout,
		Message:   "lease expired before the attempt completed; outcome unknown, not replayed automatically",
		Retryable: false,
	})
	return string(b)
}()

var errRollback = errors.New("jobs: rollback")

func (q *Queue) tx(ctx context.Context, fn func(tx *sql.Tx) error) error {
	tx, err := q.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		if errors.Is(err, errRollback) {
			return nil
		}
		return err
	}
	return tx.Commit()
}

// Heartbeat extends the lease held by owner on id and reports whether cancellation
// has been requested for it.
func (q *Queue) Heartbeat(ctx context.Context, owner, id string, lease time.Duration) (bool, error) {
	if lease <= 0 {
		lease = 30 * time.Second
	}
	now := q.now().UTC()
	var state string
	err := q.db.QueryRowContext(ctx,
		`UPDATE jobs SET lease_expires_at = ?, updated_at = ?
		 WHERE id = ? AND lease_owner = ? AND state IN ('running','cancel_requested')
		 RETURNING state`,
		fmtTime(now.Add(lease)), fmtTime(now), id, owner).Scan(&state)
	if errors.Is(err, sql.ErrNoRows) {
		return false, httpx.Errorf(httpx.CodeConflict, "lease for job %q is not held by %q", id, owner)
	}
	if err != nil {
		return false, err
	}
	return State(state) == StateCancelRequested, nil
}

// Complete marks a leased job succeeded and stores its result.
func (q *Queue) Complete(ctx context.Context, owner, id string, result json.RawMessage, resultObject string) error {
	now := fmtTime(q.now().UTC())
	var res any
	if len(result) > 0 {
		res = string(result)
	}
	var obj any
	if resultObject != "" {
		obj = resultObject
	}
	return q.transition(ctx, owner, id, []State{StateRunning, StateCancelRequested},
		`UPDATE jobs SET state = ?, finished_at = ?, updated_at = ?, result_json = ?, result_object = ?,
			lease_owner = NULL, lease_expires_at = NULL, error_json = NULL WHERE id = ?`,
		string(StateSucceeded), now, now, res, obj, id)
}

// Fail records a handler failure. Retryable problems with attempts left go back to
// queued with a jittered exponential delay; otherwise the job becomes failed.
// A job whose cancellation was requested is cancelled rather than retried.
func (q *Queue) Fail(ctx context.Context, owner, id string, p *httpx.Problem) error {
	if p == nil {
		p = httpx.Errorf(httpx.CodeInternal, "job failed")
	}
	j, err := q.byOwner(ctx, owner, id)
	if err != nil {
		return err
	}
	now := q.now().UTC()
	errJSON, _ := json.Marshal(p)
	if j.State == StateCancelRequested {
		return q.MarkCancelled(ctx, owner, id)
	}
	if p.Retryable && j.Attempt < j.MaxAttempts {
		delay := q.backoff(j.Attempt)
		return q.transition(ctx, owner, id, []State{StateRunning},
			`UPDATE jobs SET state = ?, scheduled_at = ?, updated_at = ?, error_json = ?,
				lease_owner = NULL, lease_expires_at = NULL WHERE id = ?`,
			string(StateQueued), fmtTime(now.Add(delay)), fmtTime(now), string(errJSON), id)
	}
	return q.transition(ctx, owner, id, []State{StateRunning, StateCancelRequested},
		`UPDATE jobs SET state = ?, finished_at = ?, updated_at = ?, error_json = ?,
			lease_owner = NULL, lease_expires_at = NULL WHERE id = ?`,
		string(StateFailed), fmtTime(now), fmtTime(now), string(errJSON), id)
}

// MarkCancelled finishes a leased job as cancelled.
func (q *Queue) MarkCancelled(ctx context.Context, owner, id string) error {
	now := fmtTime(q.now().UTC())
	return q.transition(ctx, owner, id, []State{StateRunning, StateCancelRequested},
		`UPDATE jobs SET state = ?, finished_at = ?, updated_at = ?, lease_owner = NULL, lease_expires_at = NULL
		 WHERE id = ?`,
		string(StateCancelled), now, now, id)
}

// transition applies an owner-guarded update and verifies it took effect.
func (q *Queue) transition(ctx context.Context, owner, id string, from []State, qry string, args ...any) error {
	ph := strings.TrimSuffix(strings.Repeat("?,", len(from)), ",")
	qry += ` AND lease_owner = ? AND state IN (` + ph + `)`
	args = append(args, owner)
	for _, s := range from {
		args = append(args, string(s))
	}
	res, err := q.db.ExecContext(ctx, qry, args...)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 1 {
		return nil
	}
	return q.leaseLost(ctx, owner, id)
}

// leaseLost explains why an owner-guarded update or read did not apply.
func (q *Queue) leaseLost(ctx context.Context, owner, id string) error {
	var state string
	err := q.db.QueryRowContext(ctx, `SELECT state FROM jobs WHERE id = ?`, id).Scan(&state)
	if errors.Is(err, sql.ErrNoRows) {
		return httpx.Errorf(httpx.CodeNotFound, "job %q not found", id)
	}
	if err != nil {
		return err
	}
	return httpx.Errorf(httpx.CodeConflict, "job %q is %s and not leased by %q", id, state, owner)
}

func (q *Queue) byOwner(ctx context.Context, owner, id string) (*Job, error) {
	j, err := scanJob(q.db.QueryRowContext(ctx, jobSelect+` WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, httpx.Errorf(httpx.CodeNotFound, "job %q not found", id)
	}
	if err != nil {
		return nil, err
	}
	if !j.leased(owner) {
		return nil, q.leaseLost(ctx, owner, id)
	}
	return j, nil
}

// backoff returns the jittered delay after attempt n (1-based): full jitter over
// min(cap, base * 2^(n-1)).
func (q *Queue) backoff(attempt int) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	shift := attempt - 1
	if shift > 20 {
		shift = 20
	}
	window := float64(backoffBase) * math.Pow(2, float64(shift))
	if window > float64(backoffCap) || math.IsInf(window, 0) {
		window = float64(backoffCap)
	}
	f := q.rnd()
	if !(f >= 0 && f <= 1) {
		f = 0.5
	}
	return time.Duration(f * window)
}

// backoffWindow is the unhedged exponential window after attempt n (base 2s, cap 5m).
func backoffWindow(attempt int) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	shift := attempt - 1
	if shift > 20 {
		shift = 20
	}
	d := time.Duration(float64(backoffBase) * math.Pow(2, float64(shift)))
	if d > backoffCap || d <= 0 {
		return backoffCap
	}
	return d
}
