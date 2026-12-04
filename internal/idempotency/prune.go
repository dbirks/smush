package idempotency

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// Retention bounds applied by Prune. Without a sweeper the receipt table only
// ever grows (docs/research/outbox-replay-audit.md finding 4): an expired
// settled row is reused solely when the very same key returns, and the
// in_progress row left by a crashed attempt is never revisited at all.
const (
	// settleMargin is how long a settled receipt survives beyond replayWindow
	// before it is deleted. Past the window the row can no longer be replayed
	// (Execute re-dispatches the key instead), so the margin only absorbs skew
	// between the sweeper's clock and the row's own timestamp.
	settleMargin = time.Hour

	// abandonedAfter bounds how long an in_progress receipt may stay unsettled
	// before Prune treats it as an abandoned attempt. The reservation is
	// committed just before dispatch and settled on the same row when the
	// handler returns, so an in_progress row this old comes from a process that
	// died between the two (or from a handler still running after an hour,
	// which no device route does). It is deliberately far longer than the
	// clients' outbox retry horizon (8 attempts with exponential backoff capped
	// at 900 s ≈ 10 min), so no live client still presents the key.
	abandonedAfter = time.Hour
)

// A crashed attempt's row is deleted rather than rewritten as a terminal
// 'failed' state: the state CHECK in migration 005 admits only 'in_progress'
// and 'done', and the middleware already refuses every replay of an
// in_progress key with a non-retryable 409 "previous attempt outcome unknown",
// instructing the client to retry with a fresh key. The row therefore carries
// no response a future replay could return — it exists only as the crash guard
// that AbandonedAfter time-bounds. After Prune, a client that wrongly reuses
// the key is treated as a new attempt (the same outcome as the fresh key the
// 409 told it to mint), and a handler whose reservation was reaped mid-flight
// cannot report a false success: the settlement matches no row and Execute
// returns the unknown-outcome conflict.

// PruneReport counts the receipts Prune deleted.
type PruneReport struct {
	// Settled is the number of done rows older than the replay window plus
	// settleMargin.
	Settled int64
	// Abandoned is the number of in_progress rows older than abandonedAfter.
	Abandoned int64
}

// Total returns the number of receipts deleted in both classes.
func (r PruneReport) Total() int64 { return r.Settled + r.Abandoned }

// Prune deletes settled receipts that are past the replay window (plus a
// margin) and in_progress receipts whose attempt was abandoned. It is
// idempotent and cheap to re-run; the server calls it on the same periodic
// ticker that purges DPoP JTIs and dead enrollments (see internal/api).
func Prune(ctx context.Context, db *sql.DB, now time.Time) (PruneReport, error) {
	var rep PruneReport

	settledCutoff := now.Add(-(replayWindow + settleMargin)).UnixNano()
	res, err := db.ExecContext(ctx,
		`DELETE FROM idempotency_receipts WHERE state = ? AND created_at <= ?`,
		stateDone, settledCutoff)
	if err != nil {
		return rep, fmt.Errorf("idempotency: prune settled receipts: %w", err)
	}
	if rep.Settled, err = res.RowsAffected(); err != nil {
		return rep, fmt.Errorf("idempotency: prune settled receipts: %w", err)
	}

	// started_at is written with every reservation; rows predating migration
	// 005 carry 0, in which case created_at is the reservation time.
	abandonedCutoff := now.Add(-abandonedAfter).UnixNano()
	res, err = db.ExecContext(ctx,
		`DELETE FROM idempotency_receipts
		  WHERE state = ? AND COALESCE(NULLIF(started_at, 0), created_at) <= ?`,
		stateInProgress, abandonedCutoff)
	if err != nil {
		return rep, fmt.Errorf("idempotency: prune abandoned attempts: %w", err)
	}
	if rep.Abandoned, err = res.RowsAffected(); err != nil {
		return rep, fmt.Errorf("idempotency: prune abandoned attempts: %w", err)
	}
	return rep, nil
}
