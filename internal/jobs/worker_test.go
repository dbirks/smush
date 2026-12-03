package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/dbirks/smush/internal/httpx"
)

// discard keeps runner logs out of the test output.
var discard = slog.New(slog.NewTextHandler(io.Discard, nil))

func openFile(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	return db
}

// waitFor polls cond until it holds or the deadline passes.
func waitFor(t *testing.T, d time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("condition not met within %s", d)
}

// newLiveQueue returns a queue on a fresh database driven by the real wall clock,
// which runner tests need because retry backoff and lease expiry are observed live.
func newLiveQueue(t *testing.T) *Queue {
	t.Helper()
	db, _ := newDB(t)
	return NewQueue(db, nil)
}

func newRunner(q *Queue, owner string, lease time.Duration) *Runner {
	return &Runner{Queue: q, Owner: owner, Concurrency: 2, Lease: lease, Poll: 10 * time.Millisecond, Log: discard}
}

func TestRunnerSuccessAndRetryThenSuccess(t *testing.T) {
	q := newLiveQueue(t)
	insertApp(t, q.db, "app-a")
	q.SetRand(func() float64 { return 0.01 }) // keep the retry delay tiny but real

	ok := mustSubmit(t, q, "app-a", "dev-1", "t.ok", "k-ok", `{"n":1}`)
	var attempts int
	r := newRunner(q, "w1", 2*time.Second)
	r.Register("t.ok", func(ctx context.Context, j *Job) (json.RawMessage, error) {
		if j.ID != ok.ID {
			t.Errorf("handler got job %s", j.ID)
		}
		attempts++
		if attempts == 1 {
			return nil, httpx.Errorf(httpx.CodeUnavailable, "upstream busy")
		}
		return json.RawMessage(`{"did":"work"}`), nil
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- r.Run(ctx) }()

	waitFor(t, 10*time.Second, func() bool {
		return get(t, q, "app-a", ok.ID).State == StateSucceeded
	})
	job := get(t, q, "app-a", ok.ID)
	if attempts != 2 || job.Attempt != 2 {
		t.Fatalf("attempts=%d job.Attempt=%d want 2", attempts, job.Attempt)
	}
	if string(job.Result) != `{"did":"work"}` {
		t.Fatalf("result=%s", job.Result)
	}
	if job.Error != nil {
		t.Fatalf("error should be cleared on success: %+v", job.Error)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run returned %v", err)
	}
}

func TestRunnerTimeoutIsRetryable(t *testing.T) {
	q := newLiveQueue(t)
	insertApp(t, q.db, "app-a")
	q.SetRand(func() float64 { return 0.01 })
	job := mustSubmit(t, q, "app-a", "", "t.slow", "k", `{}`, func(r *SubmitRequest) {
		r.TimeoutMs = 60
		r.MaxAttempts = 1
	})
	r := newRunner(q, "w1", 2*time.Second)
	r.Register("t.slow", func(ctx context.Context, _ *Job) (json.RawMessage, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	go r.Run(ctx)

	waitFor(t, 5*time.Second, func() bool { return get(t, q, "app-a", job.ID).State == StateFailed })
	got := get(t, q, "app-a", job.ID)
	if got.Error == nil || got.Error.Code != httpx.CodeTimeout || !got.Error.Retryable {
		t.Fatalf("timeout error = %+v", got.Error)
	}
	if got.Attempt != 1 {
		t.Fatalf("attempt=%d", got.Attempt)
	}
}

func TestRunnerUnknownTypeFailsWithoutRetry(t *testing.T) {
	q := newLiveQueue(t)
	insertApp(t, q.db, "app-a")
	job := mustSubmit(t, q, "app-a", "", "t.nohandler", "k", `{}`)
	r := newRunner(q, "w1", 2*time.Second)
	r.Register("t.other", func(context.Context, *Job) (json.RawMessage, error) { return nil, nil })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	go r.Run(ctx)

	waitFor(t, 5*time.Second, func() bool { return get(t, q, "app-a", job.ID).State == StateFailed })
	got := get(t, q, "app-a", job.ID)
	if got.State != StateFailed || got.Attempt != 1 {
		t.Fatalf("state=%s attempt=%d", got.State, got.Attempt)
	}
	if got.Error == nil || got.Error.Code != httpx.CodeUnavailable || got.Error.Retryable {
		t.Fatalf("error = %+v", got.Error)
	}
}

func TestRunnerCooperativeCancellation(t *testing.T) {
	q := newLiveQueue(t)
	insertApp(t, q.db, "app-a")
	job := mustSubmit(t, q, "app-a", "", "t.long", "k", `{}`)
	r := newRunner(q, "w1", 300*time.Millisecond)
	started, exited := make(chan struct{}), make(chan struct{})
	r.Register("t.long", func(ctx context.Context, _ *Job) (json.RawMessage, error) {
		close(started)
		<-ctx.Done()
		close(exited)
		return nil, ctx.Err()
	})
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	go r.Run(ctx)
	<-started

	if got := get(t, q, "app-a", job.ID); got.State != StateRunning {
		t.Fatalf("state before cancel = %s", got.State)
	}
	if _, err := q.Cancel(context.Background(), "app-a", job.ID); err != nil {
		t.Fatal(err)
	}
	select {
	case <-exited:
	case <-time.After(3 * time.Second):
		t.Fatal("handler context was not cancelled")
	}
	waitFor(t, 3*time.Second, func() bool { return get(t, q, "app-a", job.ID).State == StateCancelled })
	if got := get(t, q, "app-a", job.ID); got.FinishedAt == nil {
		t.Fatalf("cancelled job has no finished_at")
	}
}

// TestServerRestartReclaimsInFlightJob is the crash-recovery case (J-01): the first
// runner dies mid-job, the process restarts, and the job is reclaimed after its lease
// expires and runs to completion.
func TestServerRestartReclaimsInFlightJob(t *testing.T) {
	db, path := newDB(t)
	q := NewQueue(db, time.Now)
	insertApp(t, db, "app-a")
	job := mustSubmit(t, q, "app-a", "dev-1", "t.restart", "k", `{"step":1}`)

	// First process: claim the job and die while the handler is still running.
	started := make(chan struct{})
	r1 := newRunner(q, "w1", 250*time.Millisecond)
	r1.Register("t.restart", func(ctx context.Context, _ *Job) (json.RawMessage, error) {
		close(started)
		<-ctx.Done()
		return nil, ctx.Err()
	})
	ctx1, cancel1 := context.WithCancel(context.Background())
	done1 := make(chan error, 1)
	go func() { done1 <- r1.Run(ctx1) }()
	<-started
	cancel1()
	if err := <-done1; err != nil {
		t.Fatalf("first runner: %v", err)
	}
	if got := get(t, q, "app-a", job.ID); got.State != StateRunning {
		t.Fatalf("interrupted job state = %s", got.State)
	}

	// Simulated process exit: the database file survives, the connection does not.
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	// Second process: reopen, wait out the old lease, and finish the job.
	db2 := openFile(t, path)
	defer db2.Close()
	q2 := NewQueue(db2, time.Now)
	r2 := newRunner(q2, "w2", 2*time.Second)
	r2.Register("t.restart", func(ctx context.Context, j *Job) (json.RawMessage, error) {
		if j.Attempt < 2 {
			t.Errorf("reclaimed attempt = %d", j.Attempt)
		}
		return json.RawMessage(`{"done":true}`), nil
	})
	ctx2, cancel2 := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel2()
	done2 := make(chan error, 1)
	go func() { done2 <- r2.Run(ctx2) }()
	waitFor(t, 6*time.Second, func() bool {
		got, err := q2.Get(context.Background(), "app-a", job.ID)
		return err == nil && got.State == StateSucceeded
	})
	got, err := q2.Get(context.Background(), "app-a", job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Attempt != 2 || string(got.Result) != `{"done":true}` {
		t.Fatalf("restarted job = %+v", got)
	}
	cancel2()
	<-done2
}

// TestRunnerShutdownLeavesLease checks that a runner stopping mid-job does not fail it.
func TestRunnerShutdownLeavesLease(t *testing.T) {
	q := newLiveQueue(t)
	insertApp(t, q.db, "app-a")
	job := mustSubmit(t, q, "app-a", "", "t.hang", "k", `{}`)
	r := newRunner(q, "w1", time.Hour)
	started := make(chan struct{})
	r.Register("t.hang", func(ctx context.Context, _ *Job) (json.RawMessage, error) {
		close(started)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(30 * time.Second):
			return nil, errors.New("should have been interrupted")
		}
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- r.Run(ctx) }()
	<-started
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run: %v", err)
	}
	got := get(t, q, "app-a", job.ID)
	if got.State != StateRunning || !got.leased("w1") {
		t.Fatalf("job after shutdown = %s leased=%v", got.State, got.leaseOwner)
	}
	// Another owner can take it once the lease is gone.
	if again, err := q.Claim(context.Background(), "w2", 1, time.Minute); err != nil || len(again) != 0 {
		t.Fatalf("live lease stolen: %+v %v", again, err)
	}
}

func TestRunnerDefaults(t *testing.T) {
	r := &Runner{}
	c, lease, poll := r.Config()
	if c != DefaultConcurrency || lease != DefaultLease || poll != DefaultPoll {
		t.Fatalf("defaults: %d %s %s", c, lease, poll)
	}
	if err := r.Run(context.Background()); err == nil {
		t.Fatal("Run without a queue must fail")
	}
	qdb, _ := newDB(t)
	r = &Runner{Queue: NewQueue(qdb, nil), Concurrency: -1, Lease: -1, Poll: -1, Log: discard}
	if c, lease, poll = r.Config(); c != DefaultConcurrency || lease != DefaultLease || poll != DefaultPoll {
		t.Fatalf("clamped defaults: %d %s %s", c, lease, poll)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if err := r.Run(ctx); err != nil {
		t.Fatalf("idle Run: %v", err)
	}
}
