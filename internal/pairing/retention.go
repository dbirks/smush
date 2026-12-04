package pairing

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/dbirks/smush/internal/store"
)

// EnrollmentRetention is how long an enrollment row is kept after its expiry
// before Purge deletes it (RR8-002).
//
// Rationale for 24 h: a row is functionally dead the moment it expires. Pending
// enrollments live for EnrollmentTTL (5 min); an approved row can only be
// redeemed while now < expires_at (Poll/redeem check it), and denied/expired/
// redeemed are terminal. So retention past the expiry has no effect on the
// protocol — it only keeps the pairing history readable in the admin console
// (the enrollments list on the console Devices page) and debuggable for the day it happened,
// which is also the window in which a user comes back reporting "my pairing
// failed this morning". Beyond that the device itself lives on in the devices
// table and the decision in the audit log. 24 h is the shortest retention that
// covers one operator day across timezones, and it also bounds how long the
// device-code/phrase hashes (the only secret-ish columns here) sit in the
// database after they stopped being usable.
const EnrollmentRetention = 24 * time.Hour

// lazyPurgeInterval bounds how often CreateEnrollment runs the retention sweep
// in one process. The sweep is one DELETE over a table the limits keep small,
// so the cap is about keeping housekeeping off the pairing path rather than
// about correctness; a restart always re-arms it.
const lazyPurgeInterval = time.Hour

// Purge deletes enrollment rows that can no longer move through the state
// machine: every row whose expiry is more than EnrollmentRetention in the past,
// with pending rows additionally guarded by their own (unexpired) window so a
// live pairing attempt is never removed even if the retention is configured
// shorter than EnrollmentTTL. Mirrors devices.PurgeJTI: same clock injection,
// same "delete everything strictly past its retention" shape.
//
// It reports how many rows it removed.
func Purge(ctx context.Context, db *sql.DB, now time.Time) (int64, error) {
	cutoff := now.UTC().Add(-EnrollmentRetention)
	res, err := db.ExecContext(ctx,
		`DELETE FROM enrollments
		  WHERE expires_at <= ?
		    AND (state <> ? OR expires_at <= ?)`,
		store.FormatTime(cutoff), StatePending, store.FormatTime(now.UTC()))
	if err != nil {
		return 0, fmt.Errorf("pairing: purge enrollments: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("pairing: purge enrollments: %w", err)
	}
	// Keep the overlapping boundary bucket (bucket >= oldestBucket) so Purge
	// matches allowEnrollment and never expires attempts early (RR15-002).
	oldestBucket := attemptBucket(now.UTC()) - rateBucketCount
	if _, err := db.ExecContext(ctx, `DELETE FROM pairing_attempts WHERE bucket < ?`, oldestBucket); err != nil {
		return 0, fmt.Errorf("pairing: purge attempts: %w", err)
	}
	return n, nil
}

// PurgeOld runs Purge with the service clock. It is exported so the server's
// periodic cleanup wiring can call it alongside the DPoP replay purge ticker
// (internal/api); the pairing service also sweeps lazily from CreateEnrollment,
// which is the only path that grows the table (see lazyPurge).
func (s *Service) PurgeOld(ctx context.Context) error {
	_, err := Purge(ctx, s.db, s.now().UTC())
	return err
}

// lazyPurge is the best-effort retention sweep on the enrollment path, called
// from CreateEnrollment while s.createMu is held. It is throttled per process by
// lazyPurgeInterval and never fails an enrollment: a failed sweep only means the
// next create (or the server ticker) tries again.
func (s *Service) lazyPurge(ctx context.Context, now time.Time) {
	if !s.lastPurge.IsZero() && now.Sub(s.lastPurge) < lazyPurgeInterval {
		return
	}
	s.lastPurge = now
	// Best effort: this package has no logger, and a failed sweep only means the
	// next create (or a server ticker calling PurgeOld) retries — a pairing
	// client has nothing to act on, so the error is deliberately not surfaced.
	_, _ = Purge(ctx, s.db, now)
}
