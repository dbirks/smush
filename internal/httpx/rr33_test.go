package httpx_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/dbirks/smush/internal/httpx"
)

// RR33-004: a retryable SQLite lock that reaches WriteError unmapped must read as UNAVAILABLE
// (retryable), the verdict store.MapError produces, while a non-retryable storage failure stays
// INTERNAL.

func TestRR33IsRetryableDBErrorClassification(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"busy", errors.New("database is locked (5) (SQLITE_BUSY)"), true},
		{"upper case", errors.New("DATABASE IS LOCKED"), true},
		{"busy snapshot", errors.New("database table is busy (5) (SQLITE_BUSY_SNAPSHOT)"), true},
		{"locked", errors.New("SQLITE_LOCKED: database table is locked"), true},
		{"code text", errors.New("sqlite_busy: database handle is locked"), true},
		{"wrapped", fmt.Errorf("preview: lookup generation: %w", errors.New("database is locked (5)")), true},
		{"empty", errors.New(""), false},
		{"no such table", errors.New("no such table: generations"), false},
		{"unique", errors.New("constraint failed: UNIQUE constraint failed: servers.id"), false},
		{"disk full", errors.New("database or disk is full"), false},
		{"io", errors.New("disk I/O error"), false},
		{"canceled", context.Canceled, false},
		{"deadline", context.DeadlineExceeded, false},
		{"subprocess", errors.New("podman run failed: exit status 125"), false},
		// The client-safe text WriteError itself produces must not look retryable a second time.
		{"own message", httpx.Errorf(httpx.CodeUnavailable, "database is busy; retry"), false},
	}
	for _, tc := range cases {
		if got := httpx.IsRetryableDBError(tc.err); got != tc.want {
			t.Errorf("IsRetryableDBError(%v) = %v, want %v", tc.err, got, tc.want)
		}
	}
}

func TestRR33WriteErrorMapsRawBusyToUnavailable(t *testing.T) {
	cause := errors.New("preview: lookup generation: database is locked (5) (SQLITE_BUSY)")
	w, logBuf := call(t, cause)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", w.Code)
	}
	got, reqID := decodeError(t, w)
	if got.Code != httpx.CodeUnavailable {
		t.Fatalf("code = %s, want UNAVAILABLE", got.Code)
	}
	if !got.Retryable {
		t.Errorf("retryable = false, want true for lock contention")
	}
	if got.Message != "database is busy; retry" {
		t.Errorf("message = %q, want the fixed client-safe text", got.Message)
	}
	if reqID != "req-42" {
		t.Errorf("requestId = %q", reqID)
	}
	if strings.Contains(w.Body.String(), "SQLITE") || strings.Contains(w.Body.String(), "lookup generation") {
		t.Fatalf("body leaks the driver text: %s", w.Body.String())
	}
	if !strings.Contains(logBuf.String(), "database is locked") {
		t.Errorf("server-side record lost the cause: %s", logBuf.String())
	}
}

func TestRR33WriteErrorKeepsNonRetryableDBErrorsInternal(t *testing.T) {
	for _, msg := range []string{
		"no such table: generations",
		"database or disk is full (13) (SQLITE_FULL)",
		"constraint failed: UNIQUE constraint failed: kv.key",
	} {
		w, logBuf := call(t, errors.New("preview: apply: "+msg))
		if w.Code != http.StatusInternalServerError {
			t.Fatalf("%q: status = %d, want 500", msg, w.Code)
		}
		got, _ := decodeError(t, w)
		if got.Code != httpx.CodeInternal || got.Retryable {
			t.Errorf("%q: problem = %+v, want non-retryable INTERNAL", msg, got)
		}
		if !strings.Contains(logBuf.String(), msg) {
			t.Errorf("%q: log lost the cause: %s", msg, logBuf.String())
		}
	}
}

// The precedence rules are unchanged: cancellation still wins, a handler-chosen problem is still
// honoured, and an INTERNAL problem is still masked even when its text mentions a lock.
func TestRR33WriteErrorBusyMappingDoesNotDisplaceOtherVerdicts(t *testing.T) {
	if w, _ := call(t, fmt.Errorf("aborted: %w", context.Canceled)); w.Code != 499 {
		t.Errorf("cancelled status = %d, want 499", w.Code)
	}
	if w, _ := call(t, fmt.Errorf("slow: %w", context.DeadlineExceeded)); w.Code != http.StatusGatewayTimeout {
		t.Errorf("timeout status = %d, want 504", w.Code)
	}
	if w, _ := call(t, httpx.Errorf(httpx.CodeConflict, "generation exists")); w.Code != http.StatusConflict {
		t.Errorf("problem status = %d, want 409", w.Code)
	}
	w, logBuf := call(t, httpx.Errorf(httpx.CodeInternal, "query failed: database is locked (5)"))
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("internal problem status = %d, want 500 (a handler that mapped the error keeps its verdict)", w.Code)
	}
	if !strings.Contains(logBuf.String(), "database is locked") {
		t.Errorf("internal problem detail not logged: %s", logBuf.String())
	}
}
