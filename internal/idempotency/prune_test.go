package idempotency

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/testutil"
)

// insertReceipt writes a receipt row directly, at a caller-chosen age, so a
// test can place rows on either side of a retention boundary.
func insertReceipt(t *testing.T, db *sql.DB, key, state string, at time.Time) {
	t.Helper()
	_, err := db.Exec(
		`INSERT INTO idempotency_receipts (actor_kind, actor_id, route, key, body_sha256, status, response, created_at, state, started_at)
		 VALUES ('device', 'device', '/route', ?, 'x', 201, '{"value":"ok"}' || x'0a', ?, ?, ?)`,
		key, at.UnixNano(), state, at.UnixNano())
	if err != nil {
		t.Fatal(err)
	}
}

func receiptKeys(t *testing.T, db *sql.DB) []string {
	t.Helper()
	rows, err := db.Query(`SELECT key FROM idempotency_receipts`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var keys []string
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			t.Fatal(err)
		}
		keys = append(keys, k)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	sort.Strings(keys)
	return keys
}

func mustPrune(t *testing.T, db *sql.DB, now time.Time) PruneReport {
	t.Helper()
	rep, err := Prune(context.Background(), db, now)
	if err != nil {
		t.Fatalf("Prune: %v", err)
	}
	return rep
}

// TestPruneKeepsFreshDeletesExpired is the core retention behaviour: settled
// receipts past the replay window plus the margin go, everything inside stays,
// a prune pass over young or empty data is a no-op, and a replay of a kept
// receipt still dedupes.
func TestPruneKeepsFreshDeletesExpired(t *testing.T) {
	db := testutil.DB(t)
	clock := testutil.NewClock()
	var calls atomic.Int32
	now := clock.Now()

	w := httptest.NewRecorder()
	if err := Execute(db, clock.Now, w, deviceRequest(context.Background(), "body", "fresh"), "/route", okHandler(&calls)); err != nil {
		t.Fatalf("first dispatch: %v", err)
	}
	// A settled row exactly one minute inside the cutoff and one outside it.
	insertReceipt(t, db, "edge", stateDone, now.Add(-(replayWindow+settleMargin)+time.Minute))
	insertReceipt(t, db, "old", stateDone, now.Add(-(replayWindow+settleMargin)-time.Minute))
	// An abandoned attempt: past the replay window, well past abandonedAfter.
	insertReceipt(t, db, "stale-progress", stateInProgress, now.Add(-25*time.Hour))

	rep := mustPrune(t, db, now)
	if rep.Settled != 1 || rep.Abandoned != 1 {
		t.Fatalf("prune report = %+v, want 1 settled and 1 abandoned deleted", rep)
	}
	if got, want := strings.Join(receiptKeys(t, db), ","), "edge,fresh"; got != want {
		t.Fatalf("remaining receipts = %q, want %q", got, want)
	}

	// The kept fresh receipt still answers a replay without re-dispatching.
	w2 := httptest.NewRecorder()
	if err := Execute(db, clock.Now, w2, deviceRequest(context.Background(), "body", "fresh"), "/route", okHandler(&calls)); err != nil {
		t.Fatalf("replay after prune: %v", err)
	}
	if w2.Code != 201 || w2.Body.String() != "{\"value\":\"ok\"}\n" {
		t.Fatalf("replay = %d %q", w2.Code, w2.Body.String())
	}
	if calls.Load() != 1 {
		t.Fatalf("upstream calls = %d, want 1 (prune must not break dedupe)", calls.Load())
	}
	if rep := mustPrune(t, db, now); rep.Total() != 0 {
		t.Fatalf("second prune = %+v, want no-op", rep)
	}
}

// TestPruneInsideWindowKeepsAndReplayDedupes walks one receipt through the
// replay window: prune spares it while it is still replayable (and inside the
// margin afterwards) and only then deletes it.
func TestPruneInsideWindowKeepsAndReplayDedupes(t *testing.T) {
	db := testutil.DB(t)
	clock := testutil.NewClock()
	var calls atomic.Int32
	first := func() {
		t.Helper()
		w := httptest.NewRecorder()
		if err := Execute(db, clock.Now, w, deviceRequest(context.Background(), "body", "k"), "/route", okHandler(&calls)); err != nil {
			t.Fatalf("dispatch: %v", err)
		}
	}
	first()

	// Still inside the 24 h window: nothing to delete, replay dedupes.
	clock.Advance(23 * time.Hour)
	if rep := mustPrune(t, db, clock.Now()); rep.Total() != 0 {
		t.Fatalf("prune inside window = %+v, want no-op", rep)
	}
	w := httptest.NewRecorder()
	if err := Execute(db, clock.Now, w, deviceRequest(context.Background(), "body", "k"), "/route", okHandler(&calls)); err != nil {
		t.Fatalf("in-window replay: %v", err)
	}
	if w.Code != 201 || w.Body.String() != "{\"value\":\"ok\"}\n" || calls.Load() != 1 {
		t.Fatalf("in-window replay = %d %q calls=%d", w.Code, w.Body.String(), calls.Load())
	}

	// Past the window but inside the margin: the row is already inert, yet the
	// sweeper leaves it alone.
	clock.Advance(1*time.Hour + 2*time.Minute)
	if rep := mustPrune(t, db, clock.Now()); rep.Total() != 0 {
		t.Fatalf("prune inside margin = %+v, want no-op", rep)
	}

	// Past window plus margin: gone.
	clock.Advance(59 * time.Minute)
	if rep := mustPrune(t, db, clock.Now()); rep.Settled != 1 {
		t.Fatalf("prune after margin = %+v, want 1 settled deleted", rep)
	}
	if keys := receiptKeys(t, db); len(keys) != 0 {
		t.Fatalf("remaining receipts = %v, want none", keys)
	}
	// The pruned key now behaves like a brand-new one.
	first()
	if calls.Load() != 2 {
		t.Fatalf("upstream calls = %d, want 2 (pruned key re-dispatches)", calls.Load())
	}
}

// TestPruneInProgressAgeing checks that a live reservation survives prune
// passes and keeps its crash guard, while an attempt abandoned long ago is
// deleted — and that a deleted abandoned attempt replays as a new call, which
// is the same thing the fresh key the 409 demanded would have done.
func TestPruneInProgressAgeing(t *testing.T) {
	db := testutil.DB(t)
	clock := testutil.NewClock()
	now := clock.Now()
	var calls atomic.Int32

	insertReceipt(t, db, "live", stateInProgress, now)
	insertReceipt(t, db, "recent", stateInProgress, now.Add(-59*time.Minute))
	insertReceipt(t, db, "dead", stateInProgress, now.Add(-61*time.Minute))
	// A row whose started_at is 0 (pre-migration-005 shape) falls back to
	// created_at.
	insertReceipt(t, db, "legacy", stateInProgress, now.Add(-2*time.Hour))
	if _, err := db.Exec(
		`UPDATE idempotency_receipts SET started_at = 0, created_at = ? WHERE key = 'legacy'`,
		now.Add(-2*time.Hour).UnixNano()); err != nil {
		t.Fatal(err)
	}
	// A settled row is never judged by abandonedAfter.
	insertReceipt(t, db, "settled-recent", stateDone, now.Add(-2*time.Hour))

	rep := mustPrune(t, db, now)
	if rep.Abandoned != 2 {
		t.Fatalf("abandoned deleted = %d, want 2 (dead, legacy)", rep.Abandoned)
	}
	if got, want := strings.Join(receiptKeys(t, db), ","), "live,recent,settled-recent"; got != want {
		t.Fatalf("remaining receipts = %q, want %q", got, want)
	}

	// A young reservation still refuses the replay without touching upstream.
	w := httptest.NewRecorder()
	if err := Execute(db, clock.Now, w, deviceRequest(context.Background(), "body", "live"), "/route", okHandler(&calls)); !isUnknownOutcome(err) {
		t.Fatalf("live reservation replay = %v, want unknown-outcome conflict", err)
	}
	if calls.Load() != 0 {
		t.Fatalf("upstream calls = %d, want 0", calls.Load())
	}

	// The abandoned key is free again: it replays as a new attempt.
	first := func(key string) {
		t.Helper()
		w := httptest.NewRecorder()
		if err := Execute(db, clock.Now, w, deviceRequest(context.Background(), "body", key), "/route", okHandler(&calls)); err != nil {
			t.Fatalf("dispatch %s: %v", key, err)
		}
	}
	first("dead")
	if calls.Load() != 1 {
		t.Fatalf("upstream calls = %d, want 1 (pruned abandoned attempt re-dispatches)", calls.Load())
	}
}

// TestPruneReapsOnlyAgedInProgressInsideDispatch proves the mid-flight case is
// safe in the conservative direction: if the sweeper deletes a reservation
// while its handler is still running, the handler's success cannot be
// presented as a stored receipt — the caller gets the unknown-outcome conflict.
func TestPruneReapsOnlyAgedInProgressInsideDispatch(t *testing.T) {
	db := testutil.DB(t)
	clock := testutil.NewClock()
	var calls atomic.Int32
	handler := func(w http.ResponseWriter, r *http.Request) error {
		calls.Add(1)
		// The sweeper runs while this attempt is in flight and sees it as old.
		rep := mustPrune(t, db, clock.Now().Add(2*abandonedAfter))
		if rep.Abandoned != 1 {
			t.Fatalf("mid-flight prune = %+v, want the in-flight reservation reaped", rep)
		}
		return httpx.WriteJSON(w, 201, map[string]string{"value": "ok"})
	}
	w := httptest.NewRecorder()
	err := Execute(db, clock.Now, w, deviceRequest(context.Background(), "body", "k"), "/route", handler)
	if !isUnknownOutcome(err) {
		t.Fatalf("dispatch = %v, want unknown-outcome conflict", err)
	}
	if w.Body.Len() != 0 {
		t.Fatalf("response body = %q, want empty", w.Body.String())
	}
	if calls.Load() != 1 {
		t.Fatalf("upstream calls = %d, want 1", calls.Load())
	}
	if keys := receiptKeys(t, db); len(keys) != 0 {
		t.Fatalf("remaining receipts = %v, want none", keys)
	}
}
