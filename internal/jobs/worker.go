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

	mu       sync.Mutex
	handlers map[string]Handler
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
// waits up to 10s for in-flight handlers; unfinished jobs keep their lease so that
// they are reclaimed after the lease expires. Run returns nil on clean shutdown.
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

	for ctx.Err() == nil {
		free := takeSlots(ctx, slots, concurrency)
		if free <= 0 {
			break
		}
		claimed, err := r.Queue.Claim(ctx, r.Owner, free, lease)
		if err != nil {
			putSlots(slots, free)
			if ctx.Err() != nil {
				break
			}
			r.logger().Error("jobs: claim failed", "owner", r.Owner, "err", err)
			wait(ctx, poll)
			continue
		}
		for i := range claimed {
			job := claimed[i]
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer func() { slots <- struct{}{} }()
				r.execute(ctx, &job, lease)
			}()
		}
		putSlots(slots, free-len(claimed))
		if len(claimed) == 0 {
			wait(ctx, poll)
		}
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

// takeSlots removes up to max free slot tokens, blocking for at least one unless ctx ends.
func takeSlots(ctx context.Context, slots chan struct{}, max int) int {
	taken := 0
	for taken < max {
		select {
		case <-slots:
			taken++
			continue
		default:
			break
		}
	}
	if taken > 0 {
		return taken
	}
	select {
	case <-slots:
		return 1
	case <-ctx.Done():
		return 0
	}
}

func putSlots(slots chan struct{}, n int) {
	for i := 0; i < n; i++ {
		select {
		case slots <- struct{}{}:
		default:
		}
	}
}

// execute runs one attempt of one job and reports the outcome to the queue.
func (r *Runner) execute(runCtx context.Context, job *Job, lease time.Duration) {
	log := r.logger().With("job", job.ID, "type", job.Type, "app", job.AppID, "attempt", job.Attempt)

	h, ok := r.lookup(job.Type)
	if !ok {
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
		r.reportFail(runCtx, job, toProblem(err), log)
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

// toProblem normalises a handler error into a *httpx.Problem.
func toProblem(err error) *httpx.Problem {
	var p *httpx.Problem
	if errors.As(err, &p) {
		if p.Code == "" {
			p.Code = httpx.CodeInternal
		}
		return p
	}
	return &httpx.Problem{Code: httpx.CodeInternal, Message: err.Error(), Retryable: true}
}
