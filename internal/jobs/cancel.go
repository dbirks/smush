// Cooperative cancellation (J-01): one atomic, state-dependent update.
//
// Cancellation used to read the row and then update only the state it had just read, so
// a claim landing in between lost the cancellation while the caller was told the job was
// cancelled (M1-B2-006). The whole decision now lives in a single UPDATE … RETURNING, so
// the answer always reflects a state the row was actually in.

package jobs

import (
	"context"
	"database/sql"
	"errors"

	"github.com/dbirks/smush/internal/httpx"
)

// cancelSQL maps the pre-update state to the post-update state in one statement:
// queued → cancelled (it will never run), running → cancel_requested (the worker
// observes it on its next heartbeat), cancel_requested → unchanged, any terminal state →
// unchanged.
const cancelSQL = `UPDATE jobs
					   SET state = CASE WHEN state = 'queued' THEN 'cancelled'
										WHEN state = 'running' THEN 'cancel_requested'
										ELSE state END,
						   finished_at = CASE WHEN state = 'queued' THEN ? ELSE finished_at END,
						   updated_at = CASE WHEN state IN ('queued','running','cancel_requested') THEN ? ELSE updated_at END,
						   lease_owner = CASE WHEN state = 'queued' THEN NULL ELSE lease_owner END,
						   lease_expires_at = CASE WHEN state = 'queued' THEN NULL ELSE lease_expires_at END
					 WHERE id = ? AND app_id = ?
					 RETURNING ` + jobCols

// Cancel requests cancellation. queued → cancelled immediately; running →
// cancel_requested (the worker observes it on its next heartbeat); terminal → no-op. The
// returned job is the row as it stands after the update, so a caller can tell whether it
// stopped work before it started or only asked for cancellation.
func (q *Queue) Cancel(ctx context.Context, appID, id string) (*Job, error) {
	now := fmtTime(q.now().UTC())
	j, err := scanJob(q.db.QueryRowContext(ctx, cancelSQL, now, now, id, appID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, httpx.Errorf(httpx.CodeNotFound, "job %q not found", id)
	}
	if err != nil {
		return nil, err
	}
	return j, nil
}
