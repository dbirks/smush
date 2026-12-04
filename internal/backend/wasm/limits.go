package wasm

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/fastschema/qjs"

	"github.com/dbirks/smush/internal/httpx"
)

// acquireWait is how long Invoke waits for a free concurrency slot before
// answering QUOTA (task: non-blocking try with a short wait).
const acquireWait = 250 * time.Millisecond

const acquirePoll = 20 * time.Millisecond

// acquire takes one of MaxConcurrent slots, retrying on a short schedule.
// When the pool is saturated for acquireWait it returns a QUOTA problem
// (BE-02: concurrent invocation limits).
func (d *Driver) acquire(ctx context.Context) error {
	deadline := time.Now().Add(acquireWait)
	for {
		select {
		case d.sem <- struct{}{}:
			return nil
		case <-ctx.Done():
			return httpx.Errorf(httpx.CodeCancelled, "%s", ctx.Err())
		case <-time.After(acquirePoll):
			if time.Now().After(deadline) {
				return httpx.Errorf(httpx.CodeQuota, "backend at capacity (%d concurrent invocations)", d.limits.MaxConcurrent)
			}
		}
	}
}

func (d *Driver) release() {
	select {
	case <-d.sem:
	default:
	}
}

// sanitize trims an error to one line (drops stacks, including QuickJS "at
// ..." frames and any host stack) and caps its length, so client-visible
// messages never carry host internals.
func sanitize(err error) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	if i := strings.IndexByte(msg, '\n'); i >= 0 {
		msg = msg[:i]
	}
	msg = strings.TrimSpace(msg)
	const max = 256
	if len(msg) > max {
		msg = msg[:max] + "…"
	}
	if msg == "" {
		msg = "unknown guest error"
	}
	return msg
}

type stringsError string

func (e stringsError) Error() string { return string(e) }

// classifyGuestFault maps a guest failure (qjs panic text, wasm error, or JS
// exception) to a *httpx.Problem. It recognizes the special termination
// paths; everything else is INTERNAL with a sanitized message.
func classifyGuestFault(what string, raw string, memLimit int64) *httpx.Problem {
	lower := strings.ToLower(raw)
	switch {
	case strings.Contains(lower, "deadline exceeded"):
		// Wall-time budget expired and wazero closed the module (infinite
		// loops, hung handlers).
		return httpx.Errorf(httpx.CodeTimeout, "%s exceeded wall-time budget", what)
	case strings.Contains(lower, "context canceled"):
		return httpx.Errorf(httpx.CodeCancelled, "%s cancelled", what)
	case strings.Contains(lower, "exit_code"):
		// Guest called proc_exit (std.exit / os.exit). Per-invocation only:
		// the guest is fresh per request, so this cannot affect other
		// invocations.
		return httpx.Errorf(httpx.CodeInternal, "handler terminated the sandbox (exit)")
	}
	return httpx.Errorf(httpx.CodeInternal, "%s: %s", what, sanitize(stringsError(raw)))
}

func classifyGuestError(what string, err error, memLimit int64) *httpx.Problem {
	if errors.Is(err, qjs.ErrOutOfMemory) {
		return httpx.Errorf(httpx.CodeInternal, "sandbox out of memory (budget %d bytes)", memLimit)
	}
	return classifyGuestFault(what, err.Error(), memLimit)
}
