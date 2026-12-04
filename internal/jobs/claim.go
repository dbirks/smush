// Lease claiming and lease reconciliation (J-01): the per-kind safe-to-retry
// contract, the atomic claim statement and how expired leases are settled.
//
// Delivery is at-least-once, never exactly-once. An attempt whose lease expired has an
// ambiguous outcome: the handler may already have performed an external effect. Such an
// attempt is therefore terminalised as unknown_outcome and is only replayed when the job
// kind was explicitly registered safe to retry (M1-B2-002).

package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/dbirks/smush/internal/httpx"
)

// KindPolicy is the queue-side contract for one job kind.
type KindPolicy struct {
	// SafeToRetry lets Claim hand out a fresh attempt after a previous attempt's lease
	// expired. Set it only when the handler and every effect it can produce downstream
	// are idempotent (J-01); otherwise an expired attempt becomes unknown_outcome and
	// waits for human reconciliation. Jobs whose kind is not registered at all are
	// never replayed.
	SafeToRetry bool
}

// LeaseSettle describes one attempt that lease reconciliation settled without replaying
// it. It is the payload of the audit hook installed with SetLeaseAudit.
type LeaseSettle struct {
	JobID   string
	AppID   string
	Type    string
	Attempt int
	State   State
	Reason  string
}

// leaseExpiredReason is the detail recorded on an ambiguously settled attempt.
const leaseExpiredReason = "lease expired; outcome unknown"

// RegisterKind records p for jobType; later calls replace earlier ones. Registration is
// process-local, so every process that claims leases must register the same kinds.
func (q *Queue) RegisterKind(jobType string, p KindPolicy) {
	q.kindMu.Lock()
	defer q.kindMu.Unlock()
	if q.kinds == nil {
		q.kinds = map[string]KindPolicy{}
	}
	q.kinds[jobType] = p
}

// Policy returns the registered policy for jobType and whether it was registered.
func (q *Queue) Policy(jobType string) (KindPolicy, bool) {
	q.kindMu.Lock()
	defer q.kindMu.Unlock()
	p, ok := q.kinds[jobType]
	return p, ok
}

// safeTypes returns the registered safe-to-retry kinds, sorted so the generated SQL and
// its bind parameters are deterministic.
func (q *Queue) safeTypes() []string {
	q.kindMu.Lock()
	defer q.kindMu.Unlock()
	var out []string
	for t, p := range q.kinds {
		if p.SafeToRetry {
			out = append(out, t)
		}
	}
	sort.Strings(out)
	return out
}

// SetLeaseAudit installs fn, called for every attempt that lease reconciliation settles
// without replaying. It runs inside the reconciling transaction, so the audit record and
// the state change commit or roll back together. A nil fn removes the hook.
func (q *Queue) SetLeaseAudit(fn func(ctx context.Context, tx *sql.Tx, ev LeaseSettle)) {
	q.kindMu.Lock()
	defer q.kindMu.Unlock()
	q.leaseAudit = fn
}

func (q *Queue) auditHook() func(context.Context, *sql.Tx, LeaseSettle) {
	q.kindMu.Lock()
	defer q.kindMu.Unlock()
	return q.leaseAudit
}

// safeTypeGuard renders the SQL boolean "this row's kind may be replayed". With no
// registered kinds, only jobs declared safe on their row may be replayed.
func safeTypeGuard(safe []string) (string, []any) {
	if len(safe) == 0 {
		return "safe_to_retry = 1", nil
	}
	ph := strings.TrimSuffix(strings.Repeat("?,", len(safe)), ",")
	args := make([]any, len(safe))
	for i, t := range safe {
		args[i] = t
	}
	return "(safe_to_retry = 1 OR ((generation IS NULL OR generation = 0) AND type IN (" + ph + ")))", args
}

// expiredWhere matches attempts whose lease ran out.
const expiredWhere = `state IN ('running','cancel_requested') AND lease_expires_at IS NOT NULL AND lease_expires_at <= ?`

// settleSQL terminalises expired attempts that must not be replayed: cancellation was
// requested (restarting would ignore the caller), the kind is not safe to retry, or the
// next attempt would exceed max_attempts.
func settleSQL(guard string) string {
	return `UPDATE jobs
			   SET state = 'unknown_outcome', lease_owner = NULL, lease_expires_at = NULL,
				   finished_at = ?, updated_at = ?, error_json = ?
			 WHERE ` + expiredWhere + `
			   AND (state = 'cancel_requested' OR NOT (` + guard + `) OR attempt + 1 > max_attempts)
			 RETURNING id, app_id, type, attempt, state`
}

// claimSQL leases rows that are due: queued and scheduled, or an expired attempt of a
// safe-to-retry kind with attempts left. It never touches cancel_requested rows.
func claimSQL(guard string) string {
	return `UPDATE jobs
			   SET state = 'running', attempt = attempt + 1, lease_owner = ?, lease_expires_at = ?, updated_at = ?
			 WHERE id IN (SELECT id FROM jobs
			   WHERE (state = 'queued' AND scheduled_at <= ?)
				  OR (` + expiredWhere + ` AND (` + guard + `) AND attempt + 1 <= max_attempts)
			   ORDER BY scheduled_at ASC, id ASC LIMIT ?)
			 RETURNING ` + jobCols
}

// Claim atomically leases up to n due jobs to owner and returns them. A job whose lease
// expired is replayed only when its kind is registered KindPolicy{SafeToRetry: true} and
// attempts remain; otherwise it becomes unknown_outcome, together with any job whose
// cancellation was requested. Expired jobs are reconciled on every claim, so a queue
// drains to a settled state without a separate sweeper.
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
	nowS, expiry := fmtTime(now), fmtTime(now.Add(lease))
	guard, guardArgs := safeTypeGuard(q.safeTypes())

	var (
		out     []Job
		settled []LeaseSettle
	)
	err := q.tx(ctx, func(tx *sql.Tx) error {
		// A lease is expired only once the clock has passed lease_expires_at, so both
		// reconciliations compare against now, never against the new lease horizon.
		settleArgs := append([]any{nowS, nowS, leaseExpiredErrorJSON, nowS}, guardArgs...)
		rows, err := tx.QueryContext(ctx, settleSQL(guard), settleArgs...)
		if err != nil {
			return err
		}
		settled = settled[:0]
		for rows.Next() {
			ev := LeaseSettle{Reason: leaseExpiredReason}
			var state string
			if err := rows.Scan(&ev.JobID, &ev.AppID, &ev.Type, &ev.Attempt, &state); err != nil {
				_ = rows.Close()
				return err
			}
			ev.State = State(state)
			settled = append(settled, ev)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return err
		}
		if err := rows.Close(); err != nil {
			return err
		}

		claimArgs := []any{owner, expiry, nowS, nowS, nowS}
		claimArgs = append(claimArgs, guardArgs...)
		claimArgs = append(claimArgs, n)
		crows, err := tx.QueryContext(ctx, claimSQL(guard), claimArgs...)
		if err != nil {
			return err
		}
		out = out[:0]
		for crows.Next() {
			j, err := scanJob(crows)
			if err != nil {
				_ = crows.Close()
				return err
			}
			out = append(out, *j)
		}
		if err := crows.Err(); err != nil {
			_ = crows.Close()
			return err
		}
		if err := crows.Close(); err != nil {
			return err
		}
		if len(out) == 0 && len(settled) == 0 {
			return errRollback // nothing changed: keep the transaction cheap
		}
		if hook := q.auditHook(); hook != nil {
			for _, ev := range settled {
				hook(ctx, tx, ev)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// leaseExpiredErrorJSON is stored on jobs settled as unknown_outcome.
var leaseExpiredErrorJSON = func() string {
	b, _ := json.Marshal(&httpx.Problem{
		Code:      httpx.CodeTimeout,
		Message:   leaseExpiredReason + ", not replayed automatically",
		Retryable: false,
		Details:   map[string]any{"reason": leaseExpiredReason, "reconcile": "required"},
	})
	return string(b)
}()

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

// requeueUnstarted releases the lease of an attempt whose handler was never invoked.
// Only the worker holding the lease can know that, which makes it the one case where an
// in-flight job may be re-attempted without a safe-to-retry kind: no effect happened. A
// cancellation requested in the meantime is honoured by cancelling the job instead
// (M1-B2-002). It reports the state written, or "" when the lease was already gone.
func (q *Queue) requeueUnstarted(ctx context.Context, owner, id string) (State, error) {
	now := fmtTime(q.now().UTC())
	var state string
	err := q.db.QueryRowContext(ctx,
		`UPDATE jobs
		   SET state = CASE WHEN state = 'cancel_requested' THEN 'cancelled' ELSE 'queued' END,
			   attempt = CASE WHEN state = 'cancel_requested' THEN attempt ELSE max(0, attempt - 1) END,
			   finished_at = CASE WHEN state = 'cancel_requested' THEN ? ELSE NULL END,
			   updated_at = ?, lease_owner = NULL, lease_expires_at = NULL
		 WHERE id = ? AND lease_owner = ? AND state IN ('running','cancel_requested')
		 RETURNING state`,
		now, now, id, owner).Scan(&state)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return State(state), nil
}
