package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/testutil"
)

// newDB returns a migrated database and its file path (for reopen tests).
func newDB(t *testing.T) (*sql.DB, string) {
	t.Helper()
	db := testutil.DB(t)
	// PRAGMA database_list returns (seq, name, file).
	var seq int
	var nm, file string
	if err := db.QueryRow(`PRAGMA database_list`).Scan(&seq, &nm, &file); err != nil {
		t.Fatal(err)
	}
	if nm != "main" || !strings.HasSuffix(file, ".db") {
		t.Fatalf("unexpected database_list row: %d %s %s", seq, nm, file)
	}
	return db, file
}

// newQueue returns a queue on a fresh database plus a clock the tests control.
func newQueue(t *testing.T) (*Queue, *testutil.Clock) {
	t.Helper()
	db, _ := newDB(t)
	clk := testutil.NewClock()
	return NewQueue(db, clk.Now), clk
}

// insertApp adds the referenced apps row (the jobs table has a foreign key to it).
func insertApp(t *testing.T, db *sql.DB, id string) {
	t.Helper()
	now := time.Now().UTC().Format(time.RFC3339)
	if _, err := db.Exec(`INSERT INTO apps (id, app_key, slug, display_name, is_launcher, status, created_at, updated_at)
		VALUES (?, ?, ?, ?, 0, 'active', ?, ?)`, id, "com.test."+id, id, "Test app "+id, now, now); err != nil {
		t.Fatal(err)
	}
}

// mustSubmit submits and fails the test on error.
func mustSubmit(t *testing.T, q *Queue, app, device, jtype, key, payload string, mut ...func(*SubmitRequest)) *Job {
	t.Helper()
	r := SubmitRequest{AppID: app, DeviceID: device, Type: jtype, IdempotencyKey: key, Payload: json.RawMessage(payload)}
	for _, f := range mut {
		f(&r)
	}
	job, _, err := q.Submit(context.Background(), r)
	if err != nil {
		t.Fatalf("submit %s: %v", jtype, err)
	}
	return job
}

func get(t *testing.T, q *Queue, app, id string) *Job {
	t.Helper()
	j, err := q.Get(context.Background(), app, id)
	if err != nil {
		t.Fatalf("get %s: %v", id, err)
	}
	return j
}

func TestSubmitIdempotent(t *testing.T) {
	q, _ := newQueue(t)
	db := q.db
	insertApp(t, db, "app-a")

	job, created, err := q.Submit(context.Background(), SubmitRequest{
		AppID: "app-a", DeviceID: "dev-1", Type: "research.run", IdempotencyKey: "k1",
		Payload: json.RawMessage(`{"a":1,"b":[1,2]}`),
	})
	if err != nil || !created {
		t.Fatalf("first submit created=%v err=%v", created, err)
	}

	// Same key, same payload in different whitespace: returns the existing job.
	again, created, err := q.Submit(context.Background(), SubmitRequest{
		AppID: "app-a", DeviceID: "dev-1", Type: "research.run", IdempotencyKey: "k1",
		Payload: json.RawMessage("{  \"a\"  :  1 ,  \"b\" : [ 1 , 2 ] }"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if created || again.ID != job.ID {
		t.Fatalf("expected existing job %s, got created=%v id=%s", job.ID, created, again.ID)
	}
	if again.Payload == nil || string(again.Payload) == "" {
		t.Fatalf("payload not stored")
	}
	if again.State != StateQueued || again.Attempt != 0 || again.MaxAttempts != DefaultMaxAttempts {
		t.Fatalf("unexpected defaults: %+v", again)
	}

	// Same key, different payload: CONFLICT.
	if _, _, err := q.Submit(context.Background(), SubmitRequest{
		AppID: "app-a", DeviceID: "dev-1", Type: "research.run", IdempotencyKey: "k1",
		Payload: json.RawMessage(`{"a":2}`),
	}); codeOf(err) != httpx.CodeConflict {
		t.Fatalf("conflict expected, got %v", err)
	}

	// The key is scoped to (app, device): another device gets its own job.
	other, created, err := q.Submit(context.Background(), SubmitRequest{
		AppID: "app-a", DeviceID: "dev-2", Type: "research.run", IdempotencyKey: "k1",
		Payload: json.RawMessage(`{"a":1,"b":[1,2]}`),
	})
	if err != nil || !created || other.ID == job.ID {
		t.Fatalf("per-device submit created=%v err=%v", created, err)
	}

	// A missing app is reported, not silently accepted.
	if _, _, err := q.Submit(context.Background(), SubmitRequest{
		AppID: "nope", Type: "x", IdempotencyKey: "k", Payload: json.RawMessage(`{}`),
	}); err == nil {
		t.Fatal("expected error for unknown app")
	} else if code := codeOf(err); code != httpx.CodeNotFound {
		t.Fatalf("unknown app code=%s err=%v", code, err)
	}
}

func TestSubmitValidation(t *testing.T) {
	q, _ := newQueue(t)
	insertApp(t, q.db, "app-a")
	ctx := context.Background()
	cases := []struct {
		name string
		req  SubmitRequest
		code string
	}{
		{"bad type", SubmitRequest{AppID: "app-a", Type: "Bad_Type", IdempotencyKey: "k"}, httpx.CodeInvalidArgument},
		{"empty type", SubmitRequest{AppID: "app-a", Type: "", IdempotencyKey: "k"}, httpx.CodeInvalidArgument},
		{"long type", SubmitRequest{AppID: "app-a", Type: "a" + string(make([]byte, 70)), IdempotencyKey: "k"}, httpx.CodeInvalidArgument},
		{"no key", SubmitRequest{AppID: "app-a", Type: "ok", IdempotencyKey: ""}, httpx.CodeInvalidArgument},
		{"no app", SubmitRequest{Type: "ok", IdempotencyKey: "k"}, httpx.CodeInvalidArgument},
		{"bad json", SubmitRequest{AppID: "app-a", Type: "ok", IdempotencyKey: "k", Payload: json.RawMessage(`{`)}, httpx.CodeInvalidArgument},
		{"big payload", SubmitRequest{AppID: "app-a", Type: "ok", IdempotencyKey: "k",
			Payload: json.RawMessage(`"` + string(make([]byte, MaxPayloadBytes+1)) + `"`)}, httpx.CodeQuota},
		{"bad maxAttempts", SubmitRequest{AppID: "app-a", Type: "ok", IdempotencyKey: "k", MaxAttempts: 9999}, httpx.CodeInvalidArgument},
	}
	for _, c := range cases {
		if _, _, err := q.Submit(ctx, c.req); codeOf(err) != c.code {
			t.Errorf("%s: got %v want code %s", c.name, err, c.code)
		}
	}
}

func TestGetScopedToApp(t *testing.T) {
	q, _ := newQueue(t)
	insertApp(t, q.db, "app-a")
	insertApp(t, q.db, "app-b")
	job := mustSubmit(t, q, "app-a", "", "t.one", "k", `{"n":1}`)
	if _, err := q.Get(context.Background(), "app-b", job.ID); codeOf(err) != httpx.CodeNotFound {
		t.Fatalf("cross-app get: %v", err)
	}
	if _, err := q.Get(context.Background(), "app-a", "0197297a-0000-7000-8000-000000000000"); codeOf(err) != httpx.CodeNotFound {
		t.Fatalf("missing get: %v", err)
	}
	// List is app scoped too.
	mustSubmit(t, q, "app-b", "", "t.two", "kb", `{}`)
	if got, err := q.List(context.Background(), "app-a", "", 10); err != nil || len(got) != 1 || got[0].ID != job.ID {
		t.Fatalf("list app-a = %+v err=%v", got, err)
	}
	if got, err := q.List(context.Background(), "app-b", StateQueued, 10); err != nil || len(got) != 1 {
		t.Fatalf("list app-b = %+v err=%v", got, err)
	}
	if got, err := q.List(context.Background(), "app-a", StateRunning, 10); err != nil || len(got) != 0 {
		t.Fatalf("filtered list = %+v err=%v", got, err)
	}
}

func TestClaimExclusivity(t *testing.T) {
	q, _ := newQueue(t)
	insertApp(t, q.db, "app-a")
	for i := 0; i < 8; i++ {
		mustSubmit(t, q, "app-a", "", "t.claim", fmt.Sprintf("k-%d", i), fmt.Sprintf(`{"i":%d}`, i))
	}
	const owners = 4
	var (
		mu      sync.Mutex
		claimed []string
		wg      sync.WaitGroup
	)
	for o := 0; o < owners; o++ {
		wg.Add(1)
		go func(o int) {
			defer wg.Done()
			own := reopen(t, q)
			defer own.db.Close()
			for {
				jobs, err := own.Claim(context.Background(), fmt.Sprintf("owner-%d", o), 2, time.Minute)
				if err != nil {
					t.Errorf("claim: %v", err)
					return
				}
				if len(jobs) == 0 {
					return
				}
				mu.Lock()
				for _, j := range jobs {
					claimed = append(claimed, j.ID)
					if j.State != StateRunning || !j.leased(fmt.Sprintf("owner-%d", o)) {
						t.Errorf("claimed job not leased to owner: %+v", j)
					}
					if j.Attempt != 1 {
						t.Errorf("attempt=%d want 1", j.Attempt)
					}
				}
				mu.Unlock()
			}
		}(o)
	}
	wg.Wait()
	seen := map[string]bool{}
	for _, id := range claimed {
		if seen[id] {
			t.Fatalf("job %s leased to two owners", id)
		}
		seen[id] = true
	}
	if len(seen) != 8 {
		t.Fatalf("claimed %d distinct jobs, want 8: %v", len(seen), claimed)
	}
}

// reopen opens the same database file as an existing queue with a fresh handle,
// as a restarting process would.
func reopen(t *testing.T, q *Queue) *Queue {
	t.Helper()
	_, _, path := dbFile(t, q.db)
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return NewQueue(db, q.now)
}

// dbFile returns the (seq, name, file) row of PRAGMA database_list.
func dbFile(t testing.TB, db *sql.DB) (int, string, string) {
	t.Helper()
	var seq int
	var nm, file string
	if err := db.QueryRow(`PRAGMA database_list`).Scan(&seq, &nm, &file); err != nil {
		t.Fatal(err)
	}
	return seq, nm, file
}

func TestClaimHonoursSchedule(t *testing.T) {
	q, clk := newQueue(t)
	insertApp(t, q.db, "app-a")
	later := clk.Now().Add(time.Hour)
	mustSubmit(t, q, "app-a", "", "t.later", "k", `{}`, func(r *SubmitRequest) { r.ScheduledAt = &later })
	if got, err := q.Claim(context.Background(), "w", 5, time.Minute); err != nil || len(got) != 0 {
		t.Fatalf("future job claimed: %+v err=%v", got, err)
	}
	clk.Advance(2 * time.Hour)
	got, err := q.Claim(context.Background(), "w", 5, time.Minute)
	if err != nil || len(got) != 1 {
		t.Fatalf("due job not claimed: %+v err=%v", got, err)
	}
}

// TestExpiredLeaseSettlement covers M1-B2-002: an attempt whose lease expired has an
// ambiguous outcome and is replayed only for kinds registered safe to retry.
func TestExpiredLeaseSettlement(t *testing.T) {
	t.Run("kind not safe to retry becomes unknown_outcome", func(t *testing.T) {
		q, clk := newQueue(t)
		insertApp(t, q.db, "app-a")
		// Registering the kind with SafeToRetry false must behave like no registration.
		q.RegisterKind("t.effect", KindPolicy{SafeToRetry: false})
		if p, ok := q.Policy("t.effect"); !ok || p.SafeToRetry {
			t.Fatalf("policy = %+v registered=%v", p, ok)
		}
		if _, ok := q.Policy("t.never"); ok {
			t.Fatal("unregistered kind reported as registered")
		}
		job := mustSubmit(t, q, "app-a", "", "t.effect", "k", `{}`)

		// Attempt 1 performs an external effect and then the worker dies without
		// recording the outcome, so the lease is left to expire.
		claimed, err := q.Claim(context.Background(), "w1", 1, time.Minute)
		if err != nil || len(claimed) != 1 {
			t.Fatalf("claim: %+v %v", claimed, err)
		}
		effects := runExternalEffectOnce(t, q, "w1", job)
		clk.Advance(2 * time.Minute)

		again, err := q.Claim(context.Background(), "w2", 1, time.Minute)
		if err != nil || len(again) != 0 {
			t.Fatalf("ambiguous attempt was replayed: %+v %v", again, err)
		}
		if effects != 1 {
			t.Fatalf("external effects performed = %d, want 1", effects)
		}
		after := get(t, q, "app-a", job.ID)
		if after.State != StateUnknownOutcome {
			t.Fatalf("state = %s, want unknown_outcome", after.State)
		}
		if after.Error == nil || !strings.Contains(after.Error.Message, leaseExpiredReason) {
			t.Fatalf("error = %+v, want detail %q", after.Error, leaseExpiredReason)
		}
		if after.Error.Retryable {
			t.Fatalf("unknown outcome must not be retryable: %+v", after.Error)
		}
		if after.Attempt != 1 || after.FinishedAt == nil {
			t.Fatalf("settled job = %+v", after)
		}
		if after.leaseOwner.Valid {
			t.Fatalf("lease not released: %+v", after.leaseOwner)
		}
		// unknown_outcome is terminal: further claims never revive it.
		clk.Advance(time.Hour)
		if more, _ := q.Claim(context.Background(), "w3", 5, time.Minute); len(more) != 0 {
			t.Fatalf("settled job was replayed: %+v", more)
		}
	})

	t.Run("safe to retry kind is replayed while attempts remain", func(t *testing.T) {
		q, clk := newQueue(t)
		insertApp(t, q.db, "app-a")
		q.RegisterKind("t.idem", KindPolicy{SafeToRetry: true})
		job := mustSubmit(t, q, "app-a", "", "t.idem", "k", `{}`,
			func(r *SubmitRequest) { r.MaxAttempts = 2 })
		if first, err := q.Claim(context.Background(), "w1", 1, time.Minute); err != nil || len(first) != 1 ||
			first[0].Attempt != 1 {
			t.Fatalf("claim: %+v %v", first, err)
		}
		if live, err := q.Claim(context.Background(), "w2", 1, time.Minute); err != nil || len(live) != 0 {
			t.Fatalf("live lease was stolen: %+v %v", live, err)
		}
		clk.Advance(2 * time.Minute)
		reclaimed, err := q.Claim(context.Background(), "w2", 1, time.Minute)
		if err != nil || len(reclaimed) != 1 {
			t.Fatalf("safe attempt not reclaimed: %+v %v", reclaimed, err)
		}
		if reclaimed[0].Attempt != 2 || !reclaimed[0].leased("w2") || reclaimed[0].State != StateRunning {
			t.Fatalf("reclaimed job = %+v", reclaimed[0])
		}
		if cancel, err := q.Heartbeat(context.Background(), "w2", job.ID, time.Minute); err != nil || cancel {
			t.Fatalf("heartbeat cancel=%v err=%v", cancel, err)
		}
		// The last attempt may not be replayed either: it settles as unknown_outcome.
		clk.Advance(2 * time.Minute)
		if more, err := q.Claim(context.Background(), "w3", 1, time.Minute); err != nil || len(more) != 0 {
			t.Fatalf("exhausted safe attempt was replayed: %+v %v", more, err)
		}
		if after := get(t, q, "app-a", job.ID); after.State != StateUnknownOutcome || after.Attempt != 2 {
			t.Fatalf("job after exhausted safe retries = %+v", after)
		}
	})

	t.Run("cancelled job with an expired lease is not restarted", func(t *testing.T) {
		q, clk := newQueue(t)
		insertApp(t, q.db, "app-a")
		// Even a kind that is safe to replay must honour the cancellation.
		q.RegisterKind("t.idem", KindPolicy{SafeToRetry: true})
		job := mustSubmit(t, q, "app-a", "", "t.idem", "k", `{}`)
		if _, err := q.Claim(context.Background(), "w1", 1, time.Minute); err != nil {
			t.Fatal(err)
		}
		got, err := q.Cancel(context.Background(), "app-a", job.ID)
		if err != nil || got.State != StateCancelRequested {
			t.Fatalf("cancel running = %+v %v", got, err)
		}
		clk.Advance(2 * time.Minute)
		if again, err := q.Claim(context.Background(), "w2", 1, time.Minute); err != nil || len(again) != 0 {
			t.Fatalf("cancel_requested job was restarted: %+v %v", again, err)
		}
		after := get(t, q, "app-a", job.ID)
		if after.State != StateUnknownOutcome {
			t.Fatalf("state = %s, want unknown_outcome", after.State)
		}
		if !strings.Contains(after.Error.Message, leaseExpiredReason) {
			t.Fatalf("error = %+v", after.Error)
		}
	})

	t.Run("settling is audited inside the transaction", func(t *testing.T) {
		q, clk := newQueue(t)
		insertApp(t, q.db, "app-a")
		var seen []LeaseSettle
		q.SetLeaseAudit(func(ctx context.Context, tx *sql.Tx, ev LeaseSettle) {
			var n int
			if err := tx.QueryRow(`SELECT count(*) FROM jobs WHERE id = ? AND state = ?`,
				ev.JobID, string(ev.State)).Scan(&n); err != nil {
				t.Errorf("audit hook: %v", err)
				return
			}
			if n != 1 {
				t.Errorf("audit hook ran while the settled state was not visible in its own transaction")
			}
			seen = append(seen, ev)
		})
		job := mustSubmit(t, q, "app-a", "", "t.audit", "k", `{}`)
		if _, err := q.Claim(context.Background(), "w1", 1, time.Minute); err != nil {
			t.Fatal(err)
		}
		clk.Advance(2 * time.Minute)
		if _, err := q.Claim(context.Background(), "w2", 1, time.Minute); err != nil {
			t.Fatal(err)
		}
		if len(seen) != 1 {
			t.Fatalf("audit events = %+v, want exactly one", seen)
		}
		ev := seen[0]
		if ev.JobID != job.ID || ev.AppID != "app-a" || ev.Type != "t.audit" || ev.Attempt != 1 {
			t.Fatalf("audit event = %+v", ev)
		}
		if ev.State != StateUnknownOutcome || ev.Reason != leaseExpiredReason {
			t.Fatalf("audit event = %+v", ev)
		}
		// No settle, no audit event.
		seen = nil
		if _, err := q.Claim(context.Background(), "w2", 1, time.Minute); err != nil {
			t.Fatal(err)
		}
		if len(seen) != 0 {
			t.Fatalf("audit events after a quiet claim = %+v", seen)
		}
	})
}

// runExternalEffectOnce stands in for a non-idempotent side effect performed by a
// handler that then crashes: it runs exactly once and reports the counter.
func runExternalEffectOnce(t *testing.T, q *Queue, owner string, job *Job) int {
	t.Helper()
	var effects int
	h := func(context.Context, *Job) (json.RawMessage, error) {
		effects++ // e.g. a payment that left the building
		return nil, errors.New("worker died before recording the outcome")
	}
	if _, err := h(context.Background(), job); err == nil {
		t.Fatal("handler must report the crash")
	}
	return effects
}

func TestFailRetryBackoffAndTerminalFailure(t *testing.T) {
	q, clk := newQueue(t)
	insertApp(t, q.db, "app-a")
	q.SetRand(func() float64 { return 1 }) // full window, no jitter, for determinism

	job := mustSubmit(t, q, "app-a", "", "t.flaky", "k", `{}`, func(r *SubmitRequest) {
		r.MaxAttempts = 3
		r.SafeToRetry = true // declared safe at submit time: retryable failures requeue
	})
	lease := time.Minute

	claimed, _ := q.Claim(context.Background(), "w", 1, lease)
	if len(claimed) != 1 {
		t.Fatalf("nothing claimed")
	}
	if err := q.Fail(context.Background(), "w", job.ID, httpx.Errorf(httpx.CodeUnavailable, "upstream busy")); err != nil {
		t.Fatal(err)
	}
	got := get(t, q, "app-a", job.ID)
	if got.State != StateQueued || got.Attempt != 1 {
		t.Fatalf("after retryable fail: %+v", got)
	}
	if want := clk.Now().Add(backoffBase); !got.ScheduledAt.Equal(want) {
		t.Fatalf("scheduled_at=%s want %s", got.ScheduledAt, want)
	}
	if err := q.Fail(context.Background(), "w", job.ID, httpx.Errorf(httpx.CodeUnavailable, "again")); codeOf(err) != httpx.CodeConflict {
		t.Fatalf("fail without a lease: %v", err)
	}

	clk.Advance(backoffBase)
	if again, _ := q.Claim(context.Background(), "w", 1, lease); len(again) != 1 || again[0].Attempt != 2 {
		t.Fatalf("reclaim after backoff = %+v", again)
	}
	if err := q.Fail(context.Background(), "w", job.ID, httpx.Errorf(httpx.CodeUnavailable, "busy")); err != nil {
		t.Fatal(err)
	}
	want := clk.Now().Add(2 * backoffBase) // exponential: 2s, 4s
	if got := get(t, q, "app-a", job.ID); !got.ScheduledAt.Equal(want) {
		t.Fatalf("scheduled_at=%s want %s", got.ScheduledAt, want)
	}

	clk.Advance(2 * backoffBase)
	if again, _ := q.Claim(context.Background(), "w", 1, lease); len(again) != 1 || again[0].Attempt != 3 {
		t.Fatalf("third attempt = %+v", again)
	}
	// Last attempt: the ambiguous outcome can no longer be scheduled, so the
	// job is terminalised as unknown_outcome, not failed (M5-002).
	if err := q.Fail(context.Background(), "w", job.ID, httpx.Errorf(httpx.CodeUnavailable, "busy")); err != nil {
		t.Fatal(err)
	}
	got = get(t, q, "app-a", job.ID)
	if got.State != StateUnknownOutcome || got.FinishedAt == nil {
		t.Fatalf("final state = %s", got.State)
	}
	if got.Error == nil || got.Error.Code != httpx.CodeUnavailable || !got.Error.Retryable {
		t.Fatalf("stored error = %+v", got.Error)
	}
}

// TestFailAmbiguousSettlesUnknownOutcome covers M5-002: a timeout or an
// ambiguous transport error may already have performed the effect, so without
// a safe-to-retry declaration the attempt is terminalised as unknown_outcome
// instead of requeued.
func TestFailAmbiguousSettlesUnknownOutcome(t *testing.T) {
	run := func(t *testing.T, submit func(r *SubmitRequest), kind string, registerSafe bool, p *httpx.Problem) *Job {
		t.Helper()
		q, _ := newQueue(t)
		insertApp(t, q.db, "app-a")
		if registerSafe {
			q.RegisterKind(kind, KindPolicy{SafeToRetry: false})
		}
		job := mustSubmit(t, q, "app-a", "", kind, "k", `{}`, func(r *SubmitRequest) {
			r.MaxAttempts = 3
			submit(r)
		})
		if _, err := q.Claim(context.Background(), "w", 1, time.Minute); err != nil {
			t.Fatal(err)
		}
		if err := q.Fail(context.Background(), "w", job.ID, p); err != nil {
			t.Fatal(err)
		}
		return get(t, q, "app-a", job.ID)
	}

	t.Run("timeout on explicitly unsafe kind", func(t *testing.T) {
		got := run(t, func(r *SubmitRequest) {}, "t.pay", true, httpx.Errorf(httpx.CodeTimeout, "upstream timed out"))
		if got.State != StateUnknownOutcome || got.Attempt != 1 || got.FinishedAt == nil {
			t.Fatalf("state = %s attempt = %d, want unknown_outcome/1", got.State, got.Attempt)
		}
		if got.Error == nil || got.Error.Code != httpx.CodeTimeout {
			t.Fatalf("stored error = %+v", got.Error)
		}
	})

	t.Run("transport error on unregistered kind", func(t *testing.T) {
		got := run(t, func(r *SubmitRequest) {}, "t.transfer", false, httpx.Errorf(httpx.CodeUnavailable, "connection reset"))
		if got.State != StateUnknownOutcome || got.Error == nil || got.Error.Code != httpx.CodeUnavailable {
			t.Fatalf("state = %s error = %+v, want unknown_outcome with the transport error", got.State, got.Error)
		}
	})

	t.Run("non-retryable failure still fails", func(t *testing.T) {
		got := run(t, func(r *SubmitRequest) {}, "t.pay", false, &httpx.Problem{Code: httpx.CodeInvalidArgument, Message: "bad input"})
		if got.State != StateFailed {
			t.Fatalf("state = %s, want failed", got.State)
		}
	})
}

// TestSubmitOperationHashCoversAllFields covers M5-003: the idempotency key
// is bound to every operation-defining submit field, including resolved
// defaults. Reusing a key with any differing field is a CONFLICT.
func TestSubmitOperationHashCoversAllFields(t *testing.T) {
	q, _ := newQueue(t)
	insertApp(t, q.db, "app-a")
	base := func() SubmitRequest {
		return SubmitRequest{
			AppID: "app-a", DeviceID: "dev-1", Type: "research.run", IdempotencyKey: "k-op",
			Payload: json.RawMessage(`{"a":1,"b":[1,2]}`),
		}
	}
	first, created, err := q.Submit(context.Background(), base())
	if err != nil || !created {
		t.Fatalf("first submit created=%v err=%v", created, err)
	}

	// Resolved defaults: explicit values equal to the defaults are the same operation.
	same, created, err := q.Submit(context.Background(), func() SubmitRequest {
		r := base()
		r.MaxAttempts = DefaultMaxAttempts
		r.TimeoutMs = DefaultTimeoutMs
		return r
	}())
	if err != nil || created || same.ID != first.ID {
		t.Fatalf("resolved defaults: created=%v err=%v", created, err)
	}
	// Whitespace-different but equivalent payload is the same operation.
	if _, created, err := q.Submit(context.Background(), func() SubmitRequest {
		r := base()
		r.Payload = json.RawMessage(`{  "a"  : 1 , "b" : [ 1 , 2 ]  }`)
		return r
	}()); err != nil || created {
		t.Fatalf("equivalent payload: created=%v err=%v", created, err)
	}

	schedule := time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC)
	cases := map[string]func(*SubmitRequest){
		"type":        func(r *SubmitRequest) { r.Type = "research.other" },
		"generation":  func(r *SubmitRequest) { r.Generation = 7 },
		"safeToRetry": func(r *SubmitRequest) { r.SafeToRetry = true },
		"maxAttempts": func(r *SubmitRequest) { r.MaxAttempts = 4 },
		"timeoutMs":   func(r *SubmitRequest) { r.TimeoutMs = 1234 },
		"scheduledAt": func(r *SubmitRequest) { r.ScheduledAt = &schedule },
		"payload":     func(r *SubmitRequest) { r.Payload = json.RawMessage(`{"a":2}`) },
	}
	for field, mutate := range cases {
		r := base()
		mutate(&r)
		if _, _, err := q.Submit(context.Background(), r); codeOf(err) != httpx.CodeConflict {
			t.Errorf("differing %s: err = %v, want CONFLICT", field, err)
		}
	}
	// The stored job is untouched by the conflicts.
	if got := get(t, q, "app-a", first.ID); got.State != StateQueued {
		t.Fatalf("original job = %+v", got)
	}
}

// TestSubmitConcurrentDuplicate covers the M5-003 race: identical concurrent
// submits for one key create exactly one job.
func TestSubmitConcurrentDuplicate(t *testing.T) {
	q, _ := newQueue(t)
	insertApp(t, q.db, "app-a")
	const n = 8
	var wg sync.WaitGroup
	created := make(chan bool, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, c, err := q.Submit(context.Background(), SubmitRequest{
				AppID: "app-a", DeviceID: "dev-1", Type: "research.run", IdempotencyKey: "k-race",
				Payload: json.RawMessage(`{"a":1}`),
			})
			if err != nil {
				t.Errorf("submit: %v", err)
				return
			}
			created <- c
		}()
	}
	wg.Wait()
	close(created)
	got := 0
	for c := range created {
		if c {
			got++
		}
	}
	if got != 1 {
		t.Fatalf("created=%d, want exactly 1", got)
	}
}

func TestFailNonRetryableAndComplete(t *testing.T) {
	q, _ := newQueue(t)
	insertApp(t, q.db, "app-a")
	job := mustSubmit(t, q, "app-a", "", "t.once", "k", `{}`, func(r *SubmitRequest) { r.MaxAttempts = 5 })
	if _, err := q.Claim(context.Background(), "w", 1, time.Minute); err != nil {
		t.Fatal(err)
	}
	p := &httpx.Problem{Code: httpx.CodeInvalidArgument, Message: "bad input"}
	if err := q.Fail(context.Background(), "w", job.ID, p); err != nil {
		t.Fatal(err)
	}
	if got := get(t, q, "app-a", job.ID); got.State != StateFailed || got.Attempt != 1 {
		t.Fatalf("non-retryable fail: state=%s attempt=%d", got.State, got.Attempt)
	}

	// Completing a job that another owner leased is refused.
	other := mustSubmit(t, q, "app-a", "", "t.once", "k2", `{}`)
	if _, err := q.Claim(context.Background(), "w1", 1, time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := q.Complete(context.Background(), "w2", other.ID, nil, ""); codeOf(err) != httpx.CodeConflict {
		t.Fatalf("complete by non-owner: %v", err)
	}
	if err := q.Complete(context.Background(), "w1", other.ID, json.RawMessage(`{"ok":true}`), "objects/42"); err != nil {
		t.Fatal(err)
	}
	got := get(t, q, "app-a", other.ID)
	if got.State != StateSucceeded || got.ResultObject != "objects/42" || string(got.Result) != `{"ok":true}` {
		t.Fatalf("completed job = %+v", got)
	}
	if got.leaseOwner.Valid {
		t.Fatalf("lease not cleared: %+v", got.leaseOwner)
	}
	// Terminal jobs are not claimable again.
	if again, _ := q.Claim(context.Background(), "w1", 5, time.Minute); len(again) != 0 {
		t.Fatalf("terminal job re-claimed: %+v", again)
	}
}

func TestCancelQueuedAndRunning(t *testing.T) {
	q, _ := newQueue(t)
	insertApp(t, q.db, "app-a")

	// queued cancels immediately.
	queued := mustSubmit(t, q, "app-a", "", "t.q", "k1", `{}`)
	got, err := q.Cancel(context.Background(), "app-a", queued.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != StateCancelled || got.FinishedAt == nil {
		t.Fatalf("cancel queued: %+v", got)
	}
	if _, err := q.Cancel(context.Background(), "app-a", queued.ID); err != nil {
		t.Fatalf("re-cancel of terminal job must be a no-op: %v", err)
	}

	// running only requests cancellation until the worker acknowledges it.
	running := mustSubmit(t, q, "app-a", "", "t.r", "k2", `{}`)
	if _, err := q.Claim(context.Background(), "w", 1, time.Minute); err != nil {
		t.Fatal(err)
	}
	got, err = q.Cancel(context.Background(), "app-a", running.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != StateCancelRequested {
		t.Fatalf("cancel running: state=%s", got.State)
	}
	if cancel, err := q.Heartbeat(context.Background(), "w", running.ID, time.Minute); err != nil || !cancel {
		t.Fatalf("heartbeat cancel=%v err=%v", cancel, err)
	}
	if err := q.MarkCancelled(context.Background(), "w", running.ID); err != nil {
		t.Fatal(err)
	}
	if got := get(t, q, "app-a", running.ID); got.State != StateCancelled || got.FinishedAt == nil {
		t.Fatalf("after MarkCancelled: %+v", got)
	}
	// A cancelled job is never retried even when attempts remain.
	if again, _ := q.Claim(context.Background(), "w", 5, time.Minute); len(again) != 0 {
		t.Fatalf("cancelled job re-claimed: %+v", again)
	}
	// Fail on a cancel_requested job settles as cancelled, not queued.
	job3 := mustSubmit(t, q, "app-a", "", "t.r", "k3", `{}`)
	if _, err := q.Claim(context.Background(), "w", 1, time.Minute); err != nil {
		t.Fatal(err)
	}
	if _, err := q.Cancel(context.Background(), "app-a", job3.ID); err != nil {
		t.Fatal(err)
	}
	if err := q.Fail(context.Background(), "w", job3.ID, httpx.Errorf(httpx.CodeTimeout, "ctx done")); err != nil {
		t.Fatal(err)
	}
	if got := get(t, q, "app-a", job3.ID); got.State != StateCancelled {
		t.Fatalf("fail after cancel-request: state=%s", got.State)
	}
	if _, err := q.Cancel(context.Background(), "app-a", "app-a"); codeOf(err) != httpx.CodeNotFound {
		t.Fatalf("cancel unknown job: %v", err)
	}
}

func TestBackoffWindowCap(t *testing.T) {
	if w := backoffWindow(1); w != backoffBase {
		t.Fatalf("window(1)=%s", w)
	}
	if w := backoffWindow(2); w != 4*time.Second {
		t.Fatalf("window(2)=%s", w)
	}
	if w := backoffWindow(3); w != 8*time.Second {
		t.Fatalf("window(3)=%s", w)
	}
	if w := backoffWindow(40); w != backoffCap {
		t.Fatalf("window(40)=%s", w)
	}
	q, _ := newQueue(t)
	q.SetRand(func() float64 { return 0 })
	if d := q.backoff(3); d != 0 {
		t.Fatalf("full jitter at 0 = %s", d)
	}
	q.SetRand(func() float64 { return -1 }) // out of range falls back to half the window
	if d := q.backoff(1); d != backoffBase/2 {
		t.Fatalf("fallback jitter = %s", d)
	}
}

func codeOf(err error) string {
	var p *httpx.Problem
	if errors.As(err, &p) {
		return p.Code
	}
	return ""
}
