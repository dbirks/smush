package idempotency

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/testutil"
)

func deviceRequest(ctx context.Context, body, key string) *http.Request {
	r := httptest.NewRequest("POST", "/route", strings.NewReader(body))
	r.Header.Set("Idempotency-Key", key)
	return r.WithContext(httpx.WithActor(ctx, &httpx.Actor{Kind: httpx.ActorDevice, ID: "device"}))
}

func okHandler(calls *atomic.Int32) httpx.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		calls.Add(1)
		return httpx.WriteJSON(w, 201, map[string]string{"value": "ok"})
	}
}

func isUnknownOutcome(err error) bool {
	p, ok := err.(*httpx.Problem)
	return ok && p.Code == httpx.CodeConflict && !p.Retryable &&
		strings.Contains(p.Message, "previous attempt outcome unknown")
}

func TestReplayConcurrentConflictAndExpiry(t *testing.T) {
	db := testutil.DB(t)
	clock := testutil.NewClock()
	var calls atomic.Int32
	run := func(body string) (*httptest.ResponseRecorder, error) {
		r := deviceRequest(context.Background(), body, "key")
		w := httptest.NewRecorder()
		err := Execute(db, clock.Now, w, r, "/route", okHandler(&calls))
		return w, err
	}
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w, err := run("body")
			if err != nil || w.Code != 201 || w.Body.String() != "{\"value\":\"ok\"}\n" {
				t.Errorf("response %v %d %s", err, w.Code, w.Body.String())
			}
		}()
	}
	wg.Wait()
	if calls.Load() != 1 {
		t.Fatalf("calls %d", calls.Load())
	}
	_, err := run("different")
	if p, ok := err.(*httpx.Problem); !ok || p.Code != httpx.CodeConflict {
		t.Fatalf("conflict: %v", err)
	}
	clock.Advance(24 * time.Hour)
	if _, err := run("different"); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 {
		t.Fatalf("calls after expiry %d", calls.Load())
	}
}

// TestInProgressReplayDoesNotRecallUpstream simulates a crashed attempt: the
// reservation committed, the response never settled. A replay must refuse
// without calling upstream, even after the replay window has passed.
func TestInProgressReplayDoesNotRecallUpstream(t *testing.T) {
	db := testutil.DB(t)
	clock := testutil.NewClock()
	var calls atomic.Int32
	at := clock.Now().UnixNano()
	if _, err := db.Exec(
		`INSERT INTO idempotency_receipts (actor_kind, actor_id, route, key, body_sha256, status, response, created_at, state, started_at)
		 VALUES ('device', 'device', '/route', 'k', x'00', 0, x'', ?, 'in_progress', ?)`, at, at); err != nil {
		t.Fatal(err)
	}
	replay := func() error {
		w := httptest.NewRecorder()
		err := Execute(db, clock.Now, w, deviceRequest(context.Background(), "body", "k"), "/route", okHandler(&calls))
		if err == nil || w.Body.Len() != 0 {
			t.Fatalf("replay wrote %d/%d body=%q, want refusal with empty body", w.Code, w.Body.Len(), w.Body.String())
		}
		return err
	}
	if err := replay(); !isUnknownOutcome(err) {
		t.Fatalf("crashed-attempt replay = %v, want non-retryable CONFLICT unknown outcome", err)
	}
	if calls.Load() != 0 {
		t.Fatalf("upstream re-invoked %d times", calls.Load())
	}
	// A crashed reservation older than the replay window is refused too: the
	// outcome is still unknown and the key must not be re-dispatched.
	clock.Advance(25 * time.Hour)
	if err := replay(); !isUnknownOutcome(err) {
		t.Fatalf("stale crashed-attempt replay = %v, want non-retryable CONFLICT unknown outcome", err)
	}
	if calls.Load() != 0 {
		t.Fatalf("upstream re-invoked %d times", calls.Load())
	}
}

// TestSettleFailureAfterUpstreamLeavesUnknownOutcome covers the crash window
// between the upstream call and the settlement: the request context dies
// after the handler ran, so the outcome write fails. The reservation must
// survive as in_progress and the replay must not re-invoke upstream.
func TestSettleFailureAfterUpstreamLeavesUnknownOutcome(t *testing.T) {
	db := testutil.DB(t)
	clock := testutil.NewClock()
	var calls atomic.Int32
	ctx, cancel := context.WithCancel(context.Background())
	r := deviceRequest(ctx, "body", "k")
	handler := func(w http.ResponseWriter, r *http.Request) error {
		calls.Add(1) // the upstream effect happened
		cancel()     // the request dies before the settlement
		return nil
	}
	w := httptest.NewRecorder()
	if err := Execute(db, clock.Now, w, r, "/route", handler); err == nil {
		t.Fatal("settle must fail when the request context is cancelled")
	}
	if calls.Load() != 1 {
		t.Fatalf("upstream calls = %d", calls.Load())
	}
	var state string
	if err := db.QueryRow(
		`SELECT state FROM idempotency_receipts WHERE actor_kind='device' AND actor_id='device' AND route='/route' AND key='k'`).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != stateInProgress {
		t.Fatalf("receipt state = %q, want in_progress after a failed settle", state)
	}
	w2 := httptest.NewRecorder()
	err := Execute(db, clock.Now, w2, deviceRequest(context.Background(), "body", "k"), "/route", okHandler(&calls))
	if !isUnknownOutcome(err) {
		t.Fatalf("replay after crashed settle = %v, want non-retryable CONFLICT unknown outcome", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("upstream calls = %d, want 1 (no re-dispatch)", calls.Load())
	}
}

// TestHandlerErrorRecordsOutcome: a handler that fails after (or without) the
// upstream effect still stores its rendered error, so a replay returns the
// same error instead of re-dispatching.
func TestHandlerErrorRecordsOutcome(t *testing.T) {
	db := testutil.DB(t)
	clock := testutil.NewClock()
	var calls atomic.Int32
	handler := func(w http.ResponseWriter, r *http.Request) error {
		calls.Add(1)
		return httpx.Errorf(httpx.CodeDenied, "capability denied")
	}
	w := httptest.NewRecorder()
	err := Execute(db, clock.Now, w, deviceRequest(context.Background(), "body", "k"), "/route", handler)
	if p, ok := err.(*httpx.Problem); !ok || p.Code != httpx.CodeDenied {
		t.Fatalf("first call = %v, want the handler's error to propagate", err)
	}
	var (
		state  string
		status int
	)
	if err := db.QueryRow(
		`SELECT state, status FROM idempotency_receipts WHERE actor_kind='device' AND actor_id='device' AND route='/route' AND key='k'`).Scan(&state, &status); err != nil {
		t.Fatal(err)
	}
	if state != stateDone || status != http.StatusForbidden {
		t.Fatalf("receipt = %q/%d, want done/%d after a handler error", state, status, http.StatusForbidden)
	}
	w2 := httptest.NewRecorder()
	if err := Execute(db, clock.Now, w2, deviceRequest(context.Background(), "body", "k"), "/route", handler); err != nil {
		t.Fatalf("replay of a stored error must succeed: %v", err)
	}
	if w2.Code != http.StatusForbidden || !strings.Contains(w2.Body.String(), "capability denied") {
		t.Fatalf("replay = %d %q", w2.Code, w2.Body.String())
	}
	if calls.Load() != 1 {
		t.Fatalf("upstream calls = %d, want 1", calls.Load())
	}
}

// TestConcurrentReservationAcrossConnections proves the reservation closes the
// window between processes: two separate database handles race for the same
// key, and exactly one of them dispatches upstream.
func TestConcurrentReservationAcrossConnections(t *testing.T) {
	db := testutil.DB(t)
	var seq int
	var name, path string
	if err := db.QueryRow(`PRAGMA database_list`).Scan(&seq, &name, &path); err != nil {
		t.Fatal(err)
	}
	db2, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db2.Close() })
	clock := testutil.NewClock()
	var calls atomic.Int32

	type outcome struct {
		code int
		body string
		err  error
	}
	run := func(d *sql.DB) outcome {
		w := httptest.NewRecorder()
		e := Execute(d, clock.Now, w, deviceRequest(context.Background(), "body", "k"), "/route", okHandler(&calls))
		return outcome{w.Code, w.Body.String(), e}
	}
	var wg sync.WaitGroup
	outs := make(chan outcome, 2)
	for _, d := range []*sql.DB{db, db2} {
		wg.Add(1)
		go func(d *sql.DB) {
			defer wg.Done()
			outs <- run(d)
		}(d)
	}
	wg.Wait()
	close(outs)
	if calls.Load() != 1 {
		t.Fatalf("upstream calls = %d, want exactly 1", calls.Load())
	}
	sawSuccess := false
	for o := range outs {
		switch {
		case o.code == http.StatusCreated && o.body == "{\"value\":\"ok\"}\n" && o.err == nil:
			// The winner, or a request that ran after it finished and replayed the stored response.
			sawSuccess = true
		case isUnknownOutcome(o.err) && o.body == "":
			// Lost the reservation race while the winner was in flight: Execute returns the 409 problem
			// for the caller to write (nothing written to w), and the upstream is untouched.
		default:
			t.Fatalf("unexpected outcome: %d %q %v", o.code, o.body, o.err)
		}
	}
	if !sawSuccess {
		t.Fatal("the reservation winner must deliver the stored response")
	}
}

func TestSettledWinnerBeforeLoserInsert(t *testing.T) {
	db := testutil.DB(t)
	var seq int
	var name, path string
	if err := db.QueryRow(`PRAGMA database_list`).Scan(&seq, &name, &path); err != nil {
		t.Fatal(err)
	}
	db2, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db2.Close() })
	entered, release := make(chan struct{}), make(chan struct{})
	beforeReserve = func(d *sql.DB) {
		if d == db2 {
			close(entered)
			<-release
		}
	}
	t.Cleanup(func() { beforeReserve = nil })
	clock := testutil.NewClock()
	var calls atomic.Int32
	type outcome struct {
		w   *httptest.ResponseRecorder
		err error
	}
	run := func(d *sql.DB) outcome {
		w := httptest.NewRecorder()
		err := Execute(d, clock.Now, w, deviceRequest(context.Background(), "body", "k"), "/route", okHandler(&calls))
		return outcome{w, err}
	}
	loser := make(chan outcome, 1)
	go func() { loser <- run(db2) }()
	<-entered
	winner := run(db)
	close(release)
	result := <-loser
	if winner.err != nil || winner.w.Code != http.StatusCreated {
		t.Fatalf("winner: %d %v", winner.w.Code, winner.err)
	}
	if result.err != nil || result.w.Code != winner.w.Code || result.w.Body.String() != winner.w.Body.String() {
		t.Fatalf("loser: %d %q %v", result.w.Code, result.w.Body.String(), result.err)
	}
	if calls.Load() != 1 {
		t.Fatalf("upstream calls = %d, want 1", calls.Load())
	}
}
