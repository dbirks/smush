// Scheduling tests for the runner (M1-B2-001): a partially occupied runner must keep
// claiming work with its free slots, must not burn CPU while it waits, must honour
// cancellation everywhere, and must not consume an attempt for a handler that never
// started.

package jobs

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/httpx"
)

// procCpuMillis returns the process-wide CPU time (user+system) in milliseconds, read
// from /proc. It returns ok=false on platforms without procfs, where the spin guard is
// skipped rather than faked.
func procCpuMillis() (int64, bool) {
	f, err := os.Open("/proc/self/stat")
	if err != nil {
		return 0, false
	}
	defer f.Close()
	line, _, err := bufio.NewReader(f).ReadLine()
	if err != nil {
		return 0, false
	}
	// utime and stime are fields 14 and 15; the comm field (2) may contain spaces, so
	// the fields are counted from the closing parenthesis: field 3 (state) is [0].
	rest := string(line[strings.LastIndexByte(string(line), ')')+1:])
	fields := strings.Fields(rest)
	if len(fields) < 13 {
		return 0, false
	}
	ticks := func(i int) int64 {
		v, err := strconv.ParseInt(fields[i], 10, 64)
		if err != nil {
			return 0
		}
		return v
	}
	const clkTck = 100 // USER_HZ, the unit /proc reports on every Linux build
	return (ticks(11) + ticks(12)) * 1000 / clkTck, true
}

// TestRunnerUsesFreeSlotsWhileBusy is the regression from the review: job B is queued
// while job A already occupies one of two slots and must still start.
func TestRunnerUsesFreeSlotsWhileBusy(t *testing.T) {
	q := newLiveQueue(t)
	insertApp(t, q.db, "app-a")
	a := mustSubmit(t, q, "app-a", "", "t.block", "ka", `{}`)

	r := newRunner(q, "w1", 30*time.Second)
	r.Concurrency = 2
	var running, peak atomic.Int32
	aStarted, release, bReturned := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var once sync.Once
	r.Register("t.block", func(ctx context.Context, j *Job) (json.RawMessage, error) {
		n := running.Add(1)
		defer running.Add(-1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		if j.ID == a.ID {
			once.Do(func() { close(aStarted) })
			<-release
			return nil, httpx.Errorf(httpx.CodeCancelled, "handler released")
		}
		close(bReturned)
		return json.RawMessage(`{"job":"b"}`), nil
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- r.Run(ctx) }()

	<-aStarted // job A now occupies one of the two slots
	b := mustSubmit(t, q, "app-a", "", "t.block", "kb", `{}`)
	select {
	case <-bReturned:
	case <-time.After(5 * time.Second):
		t.Fatal("job B never started while one slot was occupied")
	}
	if pk := peak.Load(); pk < 2 {
		t.Fatalf("peak concurrency = %d, want 2", pk)
	}
	waitFor(t, 5*time.Second, func() bool {
		got := get(t, q, "app-a", b.ID)
		return got.State == StateSucceeded && string(got.Result) == `{"job":"b"}`
	})
	close(release)
	waitFor(t, 5*time.Second, func() bool { return get(t, q, "app-a", a.ID).State == StateFailed })
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run: %v", err)
	}
}

// TestRunnerWaitsInsteadOfSpinning proves the slot wait is a wait: while every slot is
// occupied and the queue is empty the runner stays quiet for 250 ms, in loop iterations,
// claim calls and process CPU time alike.
func TestRunnerWaitsInsteadOfSpinning(t *testing.T) {
	q := newLiveQueue(t)
	insertApp(t, q.db, "app-a")
	for _, key := range []string{"k1", "k2"} {
		mustSubmit(t, q, "app-a", "", "t.hold", key, `{}`)
	}

	r := newRunner(q, "w1", time.Hour)
	r.Concurrency = 2
	r.Poll = 100 * time.Millisecond
	var wg sync.WaitGroup
	wg.Add(2)
	started := make(chan struct{}, 2)
	release := make(chan struct{})
	r.Register("t.hold", func(context.Context, *Job) (json.RawMessage, error) {
		started <- struct{}{}
		<-release
		wg.Done()
		return nil, httpx.Errorf(httpx.CodeCancelled, "handler released")
	})

	var mu sync.Mutex
	var ticks, claims, batchSize int
	r.tickHook = func() { mu.Lock(); ticks++; mu.Unlock() }
	r.claimHook = func(n int) { mu.Lock(); claims++; batchSize += n; mu.Unlock() }

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- r.Run(ctx) }()
	<-started
	<-started // both slots are now occupied and there is nothing else to claim

	cpuBefore, haveCpu := procCpuMillis()
	time.Sleep(250 * time.Millisecond)
	mu.Lock()
	ticksN, claimsN, batchN := ticks, claims, batchSize
	mu.Unlock()
	cpuAfter, _ := procCpuMillis()

	if ticksN > 6 {
		t.Fatalf("scheduling iterations = %d within ~250ms with every slot busy: the loop is spinning", ticksN)
	}
	if claimsN > 6 {
		t.Fatalf("claim calls = %d within ~250ms with every slot busy: the queue is being hammered", claimsN)
	}
	if batchN > claimsN {
		t.Fatalf("claim batch sizes %d for %d claims: the runner asks for more slots than it holds", batchN, claimsN)
	}
	if !haveCpu {
		t.Log("CPU spin guard skipped: no procfs on this platform")
	} else if burn := cpuAfter - cpuBefore; burn > 150 {
		t.Fatalf("process CPU grew %dms during 250ms of idle waiting: busy spin", burn)
	}

	close(release)
	wg.Wait()
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Run: %v", err)
	}
}

// TestRunnerShutdownIsPromptWhileASlotIsBlocked checks that cancellation is honoured in
// the wait: Run returns as soon as the in-flight handler notices, not after the lease.
func TestRunnerShutdownIsPromptWhileASlotIsBlocked(t *testing.T) {
	q := newLiveQueue(t)
	insertApp(t, q.db, "app-a")
	job := mustSubmit(t, q, "app-a", "", "t.watch", "k", `{}`)

	r := newRunner(q, "w1", time.Hour)
	r.Concurrency = 2
	started := make(chan struct{})
	r.Register("t.watch", func(ctx context.Context, _ *Job) (json.RawMessage, error) {
		close(started)
		<-ctx.Done()
		return nil, ctx.Err()
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- r.Run(ctx) }()
	<-started

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Run did not return after cancellation")
	}
	// The interrupted attempt keeps its lease, so the job is not lost or failed by us.
	got := get(t, q, "app-a", job.ID)
	if got.State != StateRunning || !got.leased("w1") {
		t.Fatalf("interrupted job = %s owner=%v", got.State, got.leaseOwner)
	}
}

// TestRunnerUnstartedAttemptIsNotConsumed covers the one case where an in-flight job may
// be replayed without a safe-to-retry kind: the handler never ran, so nothing happened.
func TestRunnerUnstartedAttemptIsNotConsumed(t *testing.T) {
	cases := []struct {
		name   string
		cancel bool
		want   State
	}{
		{"back to queued", false, StateQueued},
		{"cancelled when cancellation was requested", true, StateCancelled},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			q, _ := newQueue(t)
			insertApp(t, q.db, "app-a")
			job := mustSubmit(t, q, "app-a", "", "t.never", "k", `{}`)
			r := newRunner(q, "w1", time.Minute)
			claimed, err := q.Claim(context.Background(), "w1", 1, time.Minute)
			if err != nil || len(claimed) != 1 {
				t.Fatalf("claim: %+v %v", claimed, err)
			}
			if c.cancel {
				if _, err := q.Cancel(context.Background(), "app-a", job.ID); err != nil {
					t.Fatal(err)
				}
			}
			ran := make(chan struct{})
			r.Register("t.never", func(context.Context, *Job) (json.RawMessage, error) {
				close(ran)
				return nil, nil
			})
			ctx, cancel := context.WithCancel(context.Background())
			cancel() // shutdown already started, before the handler is invoked
			r.execute(ctx, &claimed[0], time.Minute)
			select {
			case <-ran:
				t.Fatal("handler ran during shutdown")
			default:
			}
			got := get(t, q, "app-a", job.ID)
			if got.State != c.want {
				t.Fatalf("state = %s, want %s", got.State, c.want)
			}
			if got.leaseOwner.Valid {
				t.Fatalf("lease not released: %v", got.leaseOwner)
			}
			if !c.cancel && got.Attempt != 0 {
				t.Fatalf("attempt = %d, want 0: an attempt that never started was consumed", got.Attempt)
			}
			// A queued job stays claimable by anyone.
			if !c.cancel {
				if again, err := q.Claim(context.Background(), "w2", 1, time.Minute); err != nil || len(again) != 1 {
					t.Fatalf("released job not claimable: %+v %v", again, err)
				}
			}
		})
	}
}
