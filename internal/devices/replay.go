package devices

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/store"
)

// jtiTTL is how long a DPoP jti stays in the replay store before PurgeJTI may
// drop it.
const jtiTTL = 5 * time.Minute

// jtiStoreCap bounds the live rows in dpop_jti (M3-001). Admission fails closed
// (UNAVAILABLE) at the cap instead of evicting still-valid replay entries; the
// scheduled PurgeJTI ticker reclaims expired rows so a healthy server stays
// under the cap.
const jtiStoreCap = 100000

// admitJTI records jti in the replay store for the jtiTTL retention window.
// A second admission of the same jti is a replay (DENIED problem). When the
// store already holds jtiCap or more live rows, admission fails closed with a
// retryable UNAVAILABLE problem instead of growing the table or evicting a
// valid entry (M3-001).
func admitJTI(ctx context.Context, db *sql.DB, now time.Time, jti string, jtiCap int) error {
	var n int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM dpop_jti`).Scan(&n); err != nil {
		return fmt.Errorf("devices: count replay rows: %w", err)
	}
	if n >= jtiCap {
		return httpx.Errorf(httpx.CodeUnavailable, "DPoP replay cache is full, retry later")
	}
	if _, err := db.ExecContext(ctx,
		`INSERT INTO dpop_jti (jti, seen_at, expires_at) VALUES (?, ?, ?)`,
		jti, store.FormatTime(now), store.FormatTime(now.Add(jtiTTL))); err != nil {
		if isUniqueViolation(err) {
			return httpx.Errorf(httpx.CodeDenied, "replayed proof")
		}
		return fmt.Errorf("devices: record jti: %w", err)
	}
	return nil
}

// isUniqueViolation reports whether the driver error is a UNIQUE constraint
// failure (no portable SQLSTATE is exposed by the modernc sqlite driver error
// type).
func isUniqueViolation(err error) bool {
	return strings.Contains(err.Error(), "UNIQUE constraint failed")
}

// PurgeJTI deletes dpop_jti rows whose TTL (5 minutes) has passed.
func PurgeJTI(ctx context.Context, db *sql.DB, now time.Time) error {
	if _, err := db.ExecContext(ctx, `DELETE FROM dpop_jti WHERE expires_at <= ?`, store.FormatTime(now)); err != nil {
		return fmt.Errorf("devices: purge jti: %w", err)
	}
	return nil
}
