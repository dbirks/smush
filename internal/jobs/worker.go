// Worker execution for the job queue (J-01): Runner claims jobs, executes registered
// handlers with a per-job timeout and heartbeat, honours cooperative cancellation and
// shuts down gracefully.

package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"github.com/dbirks/smush/internal/httpx"
)

// Runner defaults.
const (
	DefaultConcurrency = 5
	DefaultLease       = 30 * time.Second
	DefaultPoll        = 500 * time.Millisecond

	shutdownGrace   = 10 * time.Second
	heartbeatMinGap = 50 * time.Millisecond
)

// Handler executes one job attempt. Returning a *httpx.Problem decides retryability;
// any other error is treated as unexpected and retryable.
type Handler func(ctx context.Context, job *Job) (result json.RawMessage, err error)

// Runner polls a Queue and executes registered job types.
type Runner struct {
	Queue       *Queue
	Owner       string
	Concurrency int           // default 5
	Lease       time.Duration // default 30s
	Poll        time.Duration // default 500ms
	Log         *slog.Logger
	Fallback    Handler

	mu       sync.Mutex
	handlers map[string]Handler

	// tickHook, when set, is called at the top of every scheduling iteration of Run.
	// Tests use it to prove the loop blocks instead of busy-spinning (M1-B2-001).
	tickHook func()
	// claimHook, when set, is called with the batch size before every Queue.Claim by Run.
	// Tests use it to bound how hard an idle runner hits the queue.
	claimHook func(n int)
}

// tick announces one scheduling iteration to the test hook, if any.
func (r *Runner) tick() {
	if r.tickHook != nil {
		r.tickHook()
	}
}

// noteClaim announces a claim attempt to the test hook, if any.
func (r *Runner) noteClaim(n int) {
	if r.claimHook != nil {
		r.claimHook(n)
	}
}

// Register associates a handler with a job type; later registrations win.
func (r *Runner) Register(jobType string, h Handler) {
	if h == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.handlers == nil {
		r.handlers = map[string]Handler{}
	}
	r.handlers[jobType] = h
}

func (r *Runner) lookup(jobType string) (Handler, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	h, ok := r.handlers[jobType]
	return h, ok
}

func (r *Runner) logger() *slog.Logger {
	if r.Log != nil {
		return r.Log
	}
	return slog.Default()
}

// Config returns the runner's effective concurrency, lease and poll interval.
func (r *Runner) Config() (concurrency int, lease, poll time.Duration) {
	concurrency, lease, poll = r.Concurrency, r.Lease, r.Poll
	if concurrency <= 0 {
		concurrency = DefaultConcurrency
	}
	if lease <= 0 {
		lease = DefaultLease
	}
	if poll <= 0 {
		poll = DefaultPoll
	}
	return
}

// Run claims and executes jobs until ctx is done. On shutdown it stops claiming and
// waits up to 10s for in-flight handlers; an unfinished handler keeps its lease, so the
// attempt is reconciled later - replayed only if its kind is safe to retry, settled as
// unknown_outcome otherwise (see Claim). Run returns nil on clean shutdown.
func (r *Runner) Run(ctx context.Context) error {
	if r.Queue == nil {
		return httpx.Errorf(httpx.CodeInternal, "runner has no queue")
	}
	if r.Owner == "" {
		r.Owner = "runner-" + newID()
	}
	concurrency, lease, poll := r.Config()
	slots := make(chan struct{}, concurrency)
	for i := 0; i < concurrency; i++ {
		slots <- struct{}{}
	}
	var wg sync.WaitGroup

	// One slot token per iteration: wait for a single free slot, claim at most one job
	// for it, and go round again. Blocking on the token is what keeps an occupied runner
	// idle: the takeSlots this replaces looped until it held every token, so with any slot
	// occupied it spun on its default case, claimed no other work and never looked at
	// ctx.Done (M1-B2-001). Taking one token at a time is what lets a free slot claim new
	// work while other slots are still busy.
loop:
	for ctx.Err() == nil {
		r.tick()
		select {
		case <-slots:
		case <-ctx.Done():
			break loop
		}
		r.noteClaim(1)
		claimed, err := r.Queue.Claim(ctx, r.Owner, 1, lease)
		if err != nil {
			freeSlot(slots)
			if ctx.Err() != nil {
				break loop
			}
			r.logger().Error("jobs: claim failed", "owner", r.Owner, "err", err)
			wait(ctx, poll)
			continue
		}
		if len(claimed) == 0 {
			freeSlot(slots) // nothing due: sleep, but never while holding a slot
			wait(ctx, poll)
			continue
		}
		job := claimed[0]
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer freeSlot(slots)
			r.execute(ctx, &job, lease)
		}()
	}

	// Graceful shutdown: wait for in-flight handlers, bounded by the grace period.
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(shutdownGrace):
		r.logger().Warn("jobs: shutdown grace exceeded, leaving leases to expire",
			"owner", r.Owner, "grace", shutdownGrace.String())
	}
	if err := ctx.Err(); err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return nil
}

// wait blocks for d unless ctx is done first.
func wait(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

// freeSlot returns one slot token to the pool. The channel has capacity concurrency and
// at most concurrency tokens are ever outstanding, so the send never blocks - not even
// during shutdown, after ctx is already cancelled.
func freeSlot(slots chan struct{}) {
	slots <- struct{}{}
}

// execute runs one attempt of one job and reports the outcome to the queue.
func (r *Runner) execute(runCtx context.Context, job *Job, lease time.Duration) {
	log := r.logger().With("job", job.ID, "type", job.Type, "app", job.AppID, "attempt", job.Attempt)

	h := r.Fallback
	if job.Generation == 0 {
		if registered, ok := r.lookup(job.Type); ok {
			h = registered
		}
	}
	if h == nil {
		p := &httpx.Problem{
			Code:      httpx.CodeUnavailable,
			Message:   "no handler registered for job type " + job.Type,
			Retryable: false, // approved non-retryable: an unknown type will stay unknown
		}
		r.reportFail(runCtx, job, p, log)
		return
	}

	jobCtx, cancel := context.WithTimeout(runCtx, time.Duration(job.TimeoutMs)*time.Millisecond)
	defer cancel()

	// The handler has not been invoked yet, so this attempt cannot have produced any
	// effect. If we are already shutting down, give the lease back rather than leaving it
	// to expire: its outcome would be ambiguous and the queue would refuse to replay it.
	if runCtx.Err() != nil {
		r.releaseUnstarted(runCtx, job, log)
		return
	}

	hb := &heartbeater{runner: r, job: job, lease: lease, runCtx: runCtx, cancel: cancel}
	hb.start()
	result, err := h(jobCtx, job)
	cancelled, lostLease := hb.stop()

	switch {
	case lostLease != nil:
		// Somebody else owns the job now (lease expired or job was finished). Report
		// nothing: writing would corrupt the new owner's state.
		log.Warn("jobs: lease lost, dropping result", "err", lostLease)
	case cancelled:
		if cerr := r.Queue.MarkCancelled(context.WithoutCancel(runCtx), r.Owner, job.ID); cerr != nil {
			log.Error("jobs: mark cancelled failed", "err", cerr)
		} else {
			log.Info("jobs: cancelled")
		}
	case runCtx.Err() != nil:
		// Shutting down: leave the lease in place so the job is reclaimed later.
		log.Info("jobs: interrupted by shutdown, lease left to expire")
	case errors.Is(err, context.DeadlineExceeded) || errors.Is(jobCtx.Err(), context.DeadlineExceeded):
		log.Warn("jobs: handler timed out")
		r.reportFail(runCtx, job, &httpx.Problem{
			Code:      httpx.CodeTimeout,
			Message:   "job timed out after " + strconv.Itoa(job.TimeoutMs) + "ms",
			Retryable: true,
		}, log)
	case err != nil:
		r.reportFail(runCtx, job, toProblem(err, log), log)
	default:
		if cerr := r.Queue.Complete(context.WithoutCancel(runCtx), r.Owner, job.ID, result, ""); cerr != nil {
			log.Error("jobs: complete failed", "err", cerr)
		}
	}
}

func (r *Runner) reportFail(ctx context.Context, job *Job, p *httpx.Problem, log *slog.Logger) {
	log.Warn("jobs: attempt failed", "code", p.Code, "retryable", p.Retryable, "message", p.Message)
	if err := r.Queue.Fail(context.WithoutCancel(ctx), r.Owner, job.ID, p); err != nil {
		log.Error("jobs: report failure failed", "err", err)
	}
}

// releaseUnstarted hands back a job whose handler never ran (M1-B2-002). It uses the
// queue's conditional update, so a cancellation requested in the meantime settles the job
// as cancelled and a lease that was already taken away is left alone.
func (r *Runner) releaseUnstarted(runCtx context.Context, job *Job, log *slog.Logger) {
	state, err := r.Queue.requeueUnstarted(context.WithoutCancel(runCtx), r.Owner, job.ID)
	switch {
	case err != nil:
		log.Error("jobs: releasing unstarted attempt failed", "err", err)
	case state == "":
		log.Info("jobs: shutdown before handler start, lease already released")
	default:
		log.Info("jobs: interrupted before handler start, attempt not consumed", "releasedTo", string(state))
	}
}

// heartbeater extends a job's lease while its handler runs and records whether the
// job's cancellation was requested (or the lease was lost).
type heartbeater struct {
	runner   *Runner
	job      *Job
	lease    time.Duration
	runCtx   context.Context
	cancel   context.CancelFunc // aborts the handler context
	quit     chan struct{}
	done     chan struct{}
	mu       sync.Mutex
	wantStop bool
	lost     error
}

func (h *heartbeater) start() {
	h.quit = make(chan struct{})
	h.done = make(chan struct{})
	interval := h.lease / 3
	if interval < heartbeatMinGap {
		interval = heartbeatMinGap
	}
	go func() {
		defer close(h.done)
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-h.quit:
				return
			case <-h.runCtx.Done():
				return
			case <-t.C:
			}
			wantCancel, err := h.runner.Queue.Heartbeat(h.runCtx, h.runner.Owner, h.job.ID, h.lease)
			if err != nil {
				h.mark(err)
			} else if wantCancel {
				h.mark(nil)
			}
			if h.stopping() {
				h.cancel()
				return
			}
		}
	}()
}

func (h *heartbeater) mark(lost error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.wantStop = true
	h.lost = lost
}

func (h *heartbeater) stopping() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.wantStop
}

// stop ends the heartbeat loop and reports why it stopped: cooperative cancellation
// was requested, or the lease was lost to another owner.
func (h *heartbeater) stop() (cancelled bool, lostLease error) {
	close(h.quit)
	<-h.done
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.wantStop && h.lost == nil, h.lost
}

// internalErrorMessage is the only text an INTERNAL job failure may ever carry into
// error_json. Job rows are served verbatim by GET /jobs/{id} inside an otherwise successful
// 200 body, so the blanket INTERNAL mask in httpx.WriteError never sees them: the detail has
// to be masked before it is persisted (RR47-002). The original cause is logged server-side,
// exactly as httpx.WriteError does for live requests.
const internalErrorMessage = "internal error"

// logInternalDetail keeps the real cause of an INTERNAL job failure server-side.
func logInternalDetail(log *slog.Logger, msg string) {
	if log == nil {
		log = slog.Default()
	}
	if msg == "" {
		msg = "job handler failed without a message"
	}
	log.Error("jobs: internal handler failure, detail kept server-side", "detail", msg)
}

// toProblem normalises a handler error into a *httpx.Problem that is safe to persist. A bare
// error, and a Problem whose code is missing or INTERNAL, becomes an INTERNAL problem carrying
// only the fixed client message; its original text is logged through the runner's logger.
// Non-INTERNAL Problem messages are deliberate and user-facing, so they are kept unchanged.
func toProblem(err error, log *slog.Logger) *httpx.Problem {
	var p *httpx.Problem
	if errors.As(err, &p) {
		code := p.Code
		if code == "" {
			code = httpx.CodeInternal
		}
		if code != httpx.CodeInternal {
			return p
		}
		logInternalDetail(log, p.Message)
		// INTERNAL details are dropped too, mirroring httpx.WriteError.
		return &httpx.Problem{Code: httpx.CodeInternal, Message: internalErrorMessage, Retryable: p.Retryable}
	}
	logInternalDetail(log, err.Error())
	return &httpx.Problem{Code: httpx.CodeInternal, Message: internalErrorMessage, Retryable: true}
}
