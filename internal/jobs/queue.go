// Package jobs implements the durable SQLite job queue (J-01): idempotent submit, atomic
// lease-based claiming, heartbeats, cooperative cancellation, bounded retries with
// jittered backoff and ambiguous-outcome handling. Delivery is at-least-once, not
// exactly-once: an attempt whose lease expired is terminalised as unknown_outcome and is
// replayed only for jobs safe to retry, because its external side effects may already
// have happened. A handler failure that is retryable (timeouts, transport errors) is
// ambiguous in the same way: Fail requeues it only for safe-to-retry jobs and settles
// every other ambiguous outcome as unknown_outcome (M5-002).
package jobs

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strings"
	"sync"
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
	SafeToRetry    bool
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
	SafeToRetry    bool
	Type           string
	IdempotencyKey string
	Payload        json.RawMessage
	MaxAttempts    int
	TimeoutMs      int
	ScheduledAt    *time.Time
}

const jobCols = `id, app_id, device_id, generation, type, idempotency_key, payload_json, state, attempt,
	max_attempts, timeout_ms, lease_owner, lease_expires_at, scheduled_at, result_json, result_object,
	error_json, created_at, updated_at, finished_at, safe_to_retry`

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
		&resultObject, &errorJSON, &createdAt, &updatedAt, &finishedAt, &j.SafeToRetry)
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

	kindMu     sync.Mutex
	kinds      map[string]KindPolicy
	leaseAudit func(ctx context.Context, tx *sql.Tx, ev LeaseSettle)
}

// NewQueue returns a queue using db and the clock now. Jitter uses a
// crypto-random source unless replaced with SetRand. No job kind is safe to retry
// until a caller registers it with RegisterKind (see KindPolicy).
func NewQueue(db *sql.DB, now func() time.Time) *Queue {
	if now == nil {
		now = time.Now
	}
	return &Queue{db: db, now: now, rnd: cryptoFloat, kinds: map[string]KindPolicy{}}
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

// canonicalOp is the canonical encoding of every operation-defining submit
// field (M5-003). Field order is fixed by the struct declaration and the
// payload is the compacted JSON, so whitespace differences never conflict.
// App and device are part of the lookup key and need not appear here.
type canonicalOp struct {
	Type        string          `json:"type"`
	Generation  int64           `json:"generation"`
	SafeToRetry bool            `json:"safeToRetry"`
	MaxAttempts int             `json:"maxAttempts"`
	TimeoutMs   int             `json:"timeoutMs"`
	ScheduledAt string          `json:"scheduledAt,omitempty"`
	Payload     json.RawMessage `json:"payload"`
}

// resolveLimits validates the submit limits and fills in the defaults.
func resolveLimits(maxAttempts, timeoutMs int) (int, int, error) {
	switch {
	case maxAttempts == 0:
		maxAttempts = DefaultMaxAttempts
	case maxAttempts < 0 || maxAttempts > MaxMaxAttempts:
		return 0, 0, httpx.Errorf(httpx.CodeInvalidArgument, "maxAttempts must be 1..%d", MaxMaxAttempts)
	}
	switch {
	case timeoutMs == 0:
		timeoutMs = DefaultTimeoutMs
	case timeoutMs < 0 || timeoutMs > MaxTimeoutMs:
		return 0, 0, httpx.Errorf(httpx.CodeInvalidArgument, "timeoutMs must be 1..%d", MaxTimeoutMs)
	}
	return maxAttempts, timeoutMs, nil
}

// operationHash returns the sha256 of the canonical encoding of every
// operation-defining submit field, including resolved defaults (M5-003),
// together with the compacted payload that is stored on the job row. The
// payload_hash column holds this hash, not just the payload's.
func operationHash(r SubmitRequest) (string, []byte, error) {
	if len(r.Payload) > MaxPayloadBytes {
		return "", nil, httpx.Errorf(httpx.CodeQuota, "payload exceeds %d bytes", MaxPayloadBytes)
	}
	legacyHash, compact, err := hashPayload(r.Payload)
	if err != nil {
		return "", nil, err
	}
	if len(compact) > MaxPayloadBytes {
		return "", nil, httpx.Errorf(httpx.CodeQuota, "payload exceeds %d bytes", MaxPayloadBytes)
	}
	maxAttempts, timeoutMs, err := resolveLimits(r.MaxAttempts, r.TimeoutMs)
	if err != nil {
		return "", nil, err
	}
	op := canonicalOp{Type: r.Type, Generation: r.Generation, SafeToRetry: r.SafeToRetry,
		MaxAttempts: maxAttempts, TimeoutMs: timeoutMs, Payload: compact}
	if r.ScheduledAt != nil {
		op.ScheduledAt = fmtTime(r.ScheduledAt.UTC())
	}
	b, err := json.Marshal(op)
	if err != nil {
		return "", nil, httpx.Errorf(httpx.CodeInvalidArgument, "canonical operation: %v", err)
	}
	sum := sha256.Sum256(b)
	return "op1:" + hex.EncodeToString(sum[:]) + ":" + legacyHash + ":" + r.Type + ":" + base64.RawURLEncoding.EncodeToString(b), compact, nil
}

// OperationHashFor returns the canonical operation hash of r (M5-003). The
// It also carries the legacy payload hash and type for upgrade comparisons.
// The route layer uses it to answer idempotent resubmits before resolving the
// app's deployed backend.
func (q *Queue) OperationHashFor(r SubmitRequest) (string, error) {
	h, _, err := operationHash(r)
	return h, err
}

// Submit enqueues a job, idempotently per (app_id, device_id, idempotency_key).
// A duplicate submit is accepted only when every operation-defining field
// matches (type, generation, safeToRetry, resolved maxAttempts and timeoutMs,
// resolved schedule, compacted payload); any difference is a CONFLICT (M5-003).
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
	opHash, compact, err := operationHash(r)
	if err != nil {
		return nil, false, err
	}
	maxAttempts, timeoutMs, err := resolveLimits(r.MaxAttempts, r.TimeoutMs)
	if err != nil {
		return nil, false, err
	}

	now := q.now().UTC()
	scheduled := now
	if r.ScheduledAt != nil {
		scheduled = r.ScheduledAt.UTC()
	}
	if existing, ok, err := q.lookupIdempotent(ctx, r.AppID, r.DeviceID, r.IdempotencyKey); err != nil {
		return nil, false, err
	} else if ok {
		return existing, false, q.sameOperationOrConflict(ctx, existing, opHash)
	}

	id := newID()
	gen := any(nil)
	if r.Generation != 0 {
		gen = r.Generation
	}
	res, err := q.db.ExecContext(ctx,
		`INSERT INTO jobs (id, app_id, device_id, generation, type, idempotency_key, payload_hash, payload_json,
			state, attempt, max_attempts, timeout_ms, scheduled_at, created_at, updated_at, safe_to_retry)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 0, ?, ?, ?, ?, ?, ?)`,
		id, r.AppID, r.DeviceID, gen, r.Type, r.IdempotencyKey, strings.SplitN(opHash, ":", 3)[0]+":"+strings.SplitN(opHash, ":", 3)[1], string(compact),
		string(StateQueued), maxAttempts, timeoutMs, fmtTime(scheduled), fmtTime(now), fmtTime(now), r.SafeToRetry)
	if err != nil {
		if isUniqueViolation(err) {
			existing, ok, lerr := q.lookupIdempotent(ctx, r.AppID, r.DeviceID, r.IdempotencyKey)
			if lerr != nil {
				return nil, false, lerr
			}
			if !ok {
				return nil, false, httpx.Errorf(httpx.CodeInternal, "job insert conflict")
			}
			return existing, false, q.sameOperationOrConflict(ctx, existing, opHash)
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

// sameOperationOrConflict verifies that a resubmitted key carries the same
// canonical operation; any differing operation-defining field is a CONFLICT.
func (q *Queue) sameOperationOrConflict(ctx context.Context, j *Job, hash string) error {
	var got string
	err := q.db.QueryRowContext(ctx, `SELECT payload_hash FROM jobs WHERE id = ?`, j.ID).Scan(&got)
	if err != nil {
		return err
	}
	parts := strings.SplitN(hash, ":", 5)
	matches := len(parts) == 5 && strings.HasPrefix(got, "op1:") && got == parts[0]+":"+parts[1]
	if len(parts) == 5 && !strings.Contains(got, ":") && got == parts[2] && j.Type == parts[3] {
		var op canonicalOp
		encoded, err := base64.RawURLEncoding.DecodeString(parts[4])
		if err == nil && json.Unmarshal(encoded, &op) == nil {
			schedule := j.CreatedAt
			if op.ScheduledAt != "" {
				schedule, err = parseTime(op.ScheduledAt)
			}
			matches = err == nil && j.MaxAttempts == op.MaxAttempts && j.TimeoutMs == op.TimeoutMs &&
				j.ScheduledAt.Equal(schedule) && j.Generation == op.Generation && j.SafeToRetry == op.SafeToRetry
		}
	}
	if !matches {
		return httpx.Errorf(httpx.CodeConflict,
			"idempotency key %q already used with a different operation (type, generation, safeToRetry, limits, schedule or payload)", j.IdempotencyKey)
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

// Fail records a handler failure. A retryable failure is ambiguous: the
// handler's effect may already have happened, so a fresh attempt is scheduled
// only when the job is safe to retry (its row's safe_to_retry flag or a kind
// registered with KindPolicy{SafeToRetry: true}) and attempts remain; every
// other ambiguous outcome is terminalised as unknown_outcome and waits for
// reconciliation (M5-002). Non-retryable failures are definite and fail the
// job. A job whose cancellation was requested is cancelled rather than retried.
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
	if p.Retryable && j.Attempt < j.MaxAttempts && q.safeToRetry(j) {
		delay := q.backoff(j.Attempt)
		return q.transition(ctx, owner, id, []State{StateRunning},
			`UPDATE jobs SET state = ?, scheduled_at = ?, updated_at = ?, error_json = ?,
				lease_owner = NULL, lease_expires_at = NULL WHERE id = ?`,
			string(StateQueued), fmtTime(now.Add(delay)), fmtTime(now), string(errJSON), id)
	}
	if p.Retryable {
		// Ambiguous outcome with no safe-to-retry flag: the effect may have
		// committed, so the job is terminalised like an expired lease.
		return q.transition(ctx, owner, id, []State{StateRunning},
			`UPDATE jobs SET state = ?, finished_at = ?, updated_at = ?, error_json = ?,
				lease_owner = NULL, lease_expires_at = NULL WHERE id = ?`,
			string(StateUnknownOutcome), fmtTime(now), fmtTime(now), string(errJSON), id)
	}
	return q.transition(ctx, owner, id, []State{StateRunning, StateCancelRequested},
		`UPDATE jobs SET state = ?, finished_at = ?, updated_at = ?, error_json = ?,
			lease_owner = NULL, lease_expires_at = NULL WHERE id = ?`,
		string(StateFailed), fmtTime(now), fmtTime(now), string(errJSON), id)
}

// safeToRetry reports whether a fresh attempt of j may be scheduled after an
// ambiguous failure: the per-job flag declared at submit time, or the
// registered kind policy for its type.
func (q *Queue) safeToRetry(j *Job) bool {
	if j.SafeToRetry {
		return true
	}
	if p, ok := q.Policy(j.Type); j.Generation == 0 && ok {
		return p.SafeToRetry
	}
	return false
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
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 1 {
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
