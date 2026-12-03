// Tests for the atomicity of cancellation (M1-B2-006): a claim racing a cancel must never
// leave the caller with a job that keeps running after it was reported as cancelled.

package jobs

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/httpx"
)

// TestCancelRacesClaim runs claim against cancel a hundred times, alternating which
// operation is launched first, and requires every round to settle into one of the two
// honest answers: the job was cancelled before it ever ran, or a worker holds it and its
// heartbeat reports the cancellation request.
func TestCancelRacesClaim(t *testing.T) {
	const rounds = 100
	q, _ := newQueue(t)
	insertApp(t, q.db, "app-a")
	ctx := context.Background()

	var cancelledBeforeRun, cancelRequestedObserved int
	for i := 0; i < rounds; i++ {
		job := mustSubmit(t, q, "app-a", "", "t.race", fmt.Sprintf("k-%d", i), `{}`)
		var (
			wg      sync.WaitGroup
			claimed []Job
			claimEr error
			state   State
			cancEr  error
		)
		claim := func() { claimed, claimEr = q.Claim(ctx, "worker", 1, time.Minute) }
		cancel := func() {
			got, err := q.Cancel(ctx, "app-a", job.ID)
			if got != nil {
				state = got.State
			}
			cancEr = err
		}
		// The two operations are launched back to back in alternating order, so the winner is
		// whichever the scheduler and the database happen to let through first.
		wg.Add(2)
		claimDone, cancelDone := func() { defer wg.Done(); claim() }, func() { defer wg.Done(); cancel() }
		if i%2 == 0 {
			go claimDone()
			go cancelDone()
		} else {
			go cancelDone()
			go claimDone()
		}
		wg.Wait()

		if claimEr != nil {
			t.Fatalf("round %d: claim: %v", i, claimEr)
		}
		if cancEr != nil {
			t.Fatalf("round %d: cancel: %v", i, cancEr)
		}
		owner := ""
		if len(claimed) == 1 {
			owner = claimed[0].leaseOwner.String
		}
		switch {
		case len(claimed) == 0 && state == StateCancelled:
			// Cancel won: the job left the queue before any worker could lease it.
			cancelledBeforeRun++
			if after := get(t, q, "app-a", job.ID); after.FinishedAt == nil {
				t.Fatalf("round %d: cancelled-before-run job has no finished_at: %+v", i, after)
			}
		case len(claimed) == 1 && state == StateCancelRequested:
			// Claim won: the work is leased and the handler must be told to stop.
			cancelRequestedObserved++
			got, err := q.Get(ctx, "app-a", job.ID)
			if err != nil || got.State != StateCancelRequested {
				t.Fatalf("round %d: stored job = %+v %v", i, got, err)
			}
			if wantCancel, err := q.Heartbeat(ctx, owner, job.ID, time.Minute); err != nil || !wantCancel {
				t.Fatalf("round %d: handler observed cancel=%v err=%v", i, wantCancel, err)
			}
		case len(claimed) == 1 && state == StateCancelled:
			t.Fatalf("round %d: cancellation lost: worker leases %s while the caller was told cancelled",
				i, claimed[0].ID)
		default:
			t.Fatalf("round %d: unexpected outcome: claimed=%d state=%s", i, len(claimed), state)
		}
		// Settle the round so the next one starts from a clean queue.
		if len(claimed) == 1 {
			if err := q.MarkCancelled(ctx, owner, job.ID); err != nil {
				t.Fatalf("round %d: mark cancelled: %v", i, err)
			}
		}
	}
	t.Logf("over %d rounds: cancelled before running = %d, cancellation requested and observed = %d",
		rounds, cancelledBeforeRun, cancelRequestedObserved)
	if cancelledBeforeRun+cancelRequestedObserved != rounds {
		t.Fatalf("accounted rounds = %d+%d, want %d",
			cancelledBeforeRun, cancelRequestedObserved, rounds)
	}
	// The two branches are also checked deterministically below, because a single UPDATE
	// usually beats a claim (which probes, then writes) however the goroutines are ordered.
	queued := mustSubmit(t, q, "app-a", "", "t.race", "cancel-first", `{}`)
	if got, err := q.Cancel(ctx, "app-a", queued.ID); err != nil || got.State != StateCancelled {
		t.Fatalf("cancel before claim = %+v %v", got, err)
	}
	if again, err := q.Claim(ctx, "worker", 1, time.Minute); err != nil || len(again) != 0 {
		t.Fatalf("cancelled job was claimed: %+v %v", again, err)
	}
	running := mustSubmit(t, q, "app-a", "", "t.race", "claim-first", `{}`)
	if got, err := q.Claim(ctx, "worker", 1, time.Minute); err != nil || len(got) != 1 || got[0].ID != running.ID {
		t.Fatalf("claim before cancel = %+v %v", got, err)
	}
	if got, err := q.Cancel(ctx, "app-a", running.ID); err != nil || got.State != StateCancelRequested {
		t.Fatalf("cancel during claim = %+v %v", got, err)
	}
	if wantCancel, err := q.Heartbeat(ctx, "worker", running.ID, time.Minute); err != nil || !wantCancel {
		t.Fatalf("handler observed cancel=%v err=%v", wantCancel, err)
	}
}

// TestCancelIsAtomicPerState checks the state machine of the single cancel statement.
func TestCancelIsAtomicPerState(t *testing.T) {
	q, clk := newQueue(t)
	insertApp(t, q.db, "app-a")
	insertApp(t, q.db, "app-b")
	ctx := context.Background()

	job := mustSubmit(t, q, "app-a", "", "t.state", "k", `{}`)
	if _, err := q.Claim(ctx, "w", 1, time.Minute); err != nil {
		t.Fatal(err)
	}
	// Cancelling another app's job is not found and must not mutate it.
	if _, err := q.Cancel(ctx, "app-b", job.ID); codeOf(err) != httpx.CodeNotFound {
		t.Fatalf("cross-app cancel: %v", err)
	}
	if got := get(t, q, "app-a", job.ID); got.State != StateRunning || !got.leased("w") {
		t.Fatalf("cross-app cancel mutated the job: %+v", got)
	}
	// Repeated cancellation is idempotent and keeps the request.
	for i := 0; i < 3; i++ {
		got, err := q.Cancel(ctx, "app-a", job.ID)
		if err != nil || got.State != StateCancelRequested {
			t.Fatalf("cancel %d: %+v %v", i, got, err)
		}
	}
	// A succeeded job stays succeeded: cancellation cannot undo finished work.
	if err := q.Complete(ctx, "w", job.ID, nil, ""); err != nil {
		t.Fatal(err)
	}
	got, err := q.Cancel(ctx, "app-a", job.ID)
	if err != nil || got.State != StateSucceeded || got.FinishedAt == nil {
		t.Fatalf("cancel of a finished job = %+v %v", got, err)
	}

	// A job settled as unknown_outcome is untouched too: reconciliation is a human call.
	settled := mustSubmit(t, q, "app-a", "", "t.state", "k2", `{}`)
	if _, err := q.Claim(ctx, "w", 1, time.Minute); err != nil {
		t.Fatal(err)
	}
	clk.Advance(2 * time.Minute)
	if again, err := q.Claim(ctx, "w2", 1, time.Minute); err != nil || len(again) != 0 {
		t.Fatalf("unexpected claim: %+v %v", again, err)
	}
	if after := get(t, q, "app-a", settled.ID); after.State != StateUnknownOutcome {
		t.Fatalf("settled job = %+v", after)
	}
	if got, err := q.Cancel(ctx, "app-a", settled.ID); err != nil || got.State != StateUnknownOutcome {
		t.Fatalf("cancel of an unknown_outcome job = %+v %v", got, err)
	}
}
