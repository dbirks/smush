package httpx_test

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/dbirks/smush/internal/httpx"
)

// RR35-004: the busy/locked classifier must read the driver's result code and use its prose only as
// a fallback, so that text which merely mentions a lock — a file name, a notification title — is not
// answered as 503 UNAVAILABLE / retryable.

// driverErr mirrors modernc.org/sqlite's *Error (v1.64.0), whose unexported fields make it
// non-constructible outside the package: the exported surface the classifier relies on is
// Error() string plus Code() int.
type driverErr struct {
	code int
	msg  string
}

func (d *driverErr) Error() string { return d.msg }
func (d *driverErr) Code() int     { return d.code }

func TestRR35004ClassifiesByDriverCode(t *testing.T) {
	// Codes as the driver reports them: the primary SQLITE_BUSY/SQLITE_LOCKED and the extended
	// members of both classes, which differ from the primary code only above the low byte.
	for _, code := range []int{5, 6, 261, 262, 517, 518, 773} {
		err := &driverErr{code: code, msg: "statement failed"}
		if !httpx.IsRetryableDBError(err) {
			t.Errorf("IsRetryableDBError(code %d) = false, want lock contention by code", code)
		}
	}
	// Other result codes are not contention, even when their text mentions a lock.
	for _, code := range []int{1, 8, 11, 13, 14, 19, 266, 275} {
		err := &driverErr{code: code, msg: "database is locked (13) (SQLITE_FULL)"}
		if httpx.IsRetryableDBError(err) {
			t.Errorf("IsRetryableDBError(code %d) = true, want the driver code to settle the verdict", code)
		}
	}
}

func TestRR35004CodeSurvivesWrapping(t *testing.T) {
	// The shape internal/vault, internal/connections, internal/auth and internal/appdata hand to
	// WriteError: the driver error under one or two fmt.Errorf frames, with text that says nothing
	// about locks at all.
	cause := &driverErr{code: 517, msg: "database table is busy (517)"}
	wrapped := fmt.Errorf("vault: set: %w", cause)
	if !httpx.IsRetryableDBError(wrapped) {
		t.Errorf("IsRetryableDBError(%v) = false, want errors.As to reach the driver code", wrapped)
	}
	// Code wins over the prose of the frame it is wrapped in.
	joined := errors.Join(errors.New("notify: title \"database is locked\" rejected"), wrapped)
	if !httpx.IsRetryableDBError(joined) {
		t.Errorf("IsRetryableDBError(joined) = false, want the busy member to classify")
	}
	if httpx.IsRetryableDBError(errors.Join(errors.New("no such table: kv"), &driverErr{code: 1, msg: "no such table: kv"})) {
		t.Error("a joined SQLITE_ERROR was read as contention")
	}
	// An already-mapped error carries its own verdict and must not look retryable again.
	mapped := fmt.Errorf("outer: %w", httpx.Errorf(httpx.CodeUnavailable, "database is busy; retry"))
	if httpx.IsRetryableDBError(mapped) {
		t.Error("a Problem was re-classified as contention")
	}
}

func TestRR35004WriteErrorUsesTheDriverCode(t *testing.T) {
	w, logBuf := call(t, fmt.Errorf("vault: set: %w", &driverErr{code: 5, msg: "database is locked (5) (SQLITE_BUSY)"}))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", w.Code)
	}
	got, _ := decodeError(t, w)
	if got.Code != httpx.CodeUnavailable || !got.Retryable {
		t.Errorf("problem = %+v, want retryable UNAVAILABLE", got)
	}
	if !strings.Contains(logBuf.String(), "SQLITE_BUSY") {
		t.Errorf("server-side record lost the driver text: %s", logBuf.String())
	}
}

func TestRR35004WriteErrorKeepsUnrelatedTexts(t *testing.T) {
	for _, msg := range []string{
		`files.remove: remove /data/apps/dev.smush.x/files/database is locked.txt: no such file or directory`,
		`notify: title "database is locked" rejected`,
	} {
		w, logBuf := call(t, errors.New(msg))
		if w.Code != http.StatusInternalServerError {
			t.Fatalf("%q: status = %d, want 500 (the phrase is prose, not a lock failure)", msg, w.Code)
		}
		got, _ := decodeError(t, w)
		if got.Code != httpx.CodeInternal || got.Retryable {
			t.Errorf("%q: problem = %+v, want non-retryable INTERNAL", msg, got)
		}
		// The real cause is still logged, at error level, not as a bogus busy warning. The JSON
		// handler escapes the quotes a notification title carries.
		if want := strings.ReplaceAll(msg, `"`, `\"`); !strings.Contains(logBuf.String(), want) {
			t.Errorf("%q: log lost the cause: %s", msg, logBuf.String())
		}
		if strings.Contains(logBuf.String(), "unmapped database busy error") {
			t.Errorf("%q: still logged as a busy error: %s", msg, logBuf.String())
		}
	}
}

func TestRR35004TextFallbackStillCoversCodelessErrors(t *testing.T) {
	for _, msg := range []string{
		"database is locked (5) (SQLITE_BUSY)",
		"DATABASE IS LOCKED",
		"database table is busy (517)",
		"database is locked",
		"SQLITE_LOCKED: database table is locked",
		"SQLITE_LOCKED: database table is locked",
		"sqlite_busy: database handle is locked",
		"preview: lookup generation: database is locked (5) (SQLITE_BUSY)",
		"attempt to begin a write transaction: database is locked (517)",
	} {
		err := errors.New(msg)
		if httpx.IsRetryableDBError(err) != true {
			t.Errorf("IsRetryableDBError(%q) = false, want the driver-shaped text to classify", msg)
		}
	}
	// Text that carries the phrase anywhere other than where the driver prints it is prose.
	for _, msg := range []string{
		"remove /srv/database is locked.db: permission denied",
		"echo \"database is locked\" && exit 1",
		"title rejected: \"database is locked\", pick another",
	} {
		if got := httpx.IsRetryableDBError(errors.New(msg)); got {
			t.Errorf("IsRetryableDBError(%q) = true, want prose that only mentions a lock to stay INTERNAL", msg)
		}
	}
}
