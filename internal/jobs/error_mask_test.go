// RR47-002: job error text is served verbatim by GET /jobs/{id} inside a successful 200
// body, so an INTERNAL handler failure must never persist its raw detail, and INTERNAL rows
// stored before the fix must be masked on read.

package jobs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/httpx"
)

// rawFailure is the kind of detail a handler leaks when it returns the driver / filesystem /
// subprocess error verbatim.
const rawFailure = "sqlite: no such table secret_path /var/lib/x"

// lockedBuffer lets the runner log from its worker goroutine while the test reads it.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// storedErrorJSON reads the untouched error_json column, bypassing the read-time mask.
func storedErrorJSON(t *testing.T, q *Queue, id string) string {
	t.Helper()
	var s string
	if err := q.db.QueryRow(`SELECT COALESCE(error_json, '') FROM jobs WHERE id = ?`, id).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

// failingRunner runs one job to a terminal state with a captured log.
func failingRunner(t *testing.T, q *Queue, jtype string, h Handler) (*lockedBuffer, *Job) {
	t.Helper()
	job := mustSubmit(t, q, "app-a", "dev-1", jtype, "k-"+jtype, `{}`)
	logs := &lockedBuffer{}
	r := newRunner(q, "w1", 2*time.Second)
	r.Log = slog.New(slog.NewTextHandler(logs, nil))
	r.Register(jtype, h)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- r.Run(ctx) }()
	waitFor(t, 10*time.Second, func() bool {
		st := get(t, q, "app-a", job.ID).State
		return st == StateFailed || st == StateUnknownOutcome
	})
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("runner did not stop")
	}
	return logs, get(t, q, "app-a", job.ID)
}

func getJobView(t *testing.T, q *Queue, app, id string) (int, string) {
	t.Helper()
	h := newHandler(q)
	return do(t, h, apiCall{method: http.MethodGet, path: "/jobs/" + id + "?app=" + app, actor: adminActor})
}

// A bare (non-Problem) handler error is persisted and served as the fixed INTERNAL sentinel,
// with the original text only in the server log.
func TestInternalHandlerErrorIsMaskedInRowAndAPI(t *testing.T) {
	q := newLiveQueue(t)
	insertApp(t, q.db, "app-a")

	logs, job := failingRunner(t, q, "t.raw", func(context.Context, *Job) (json.RawMessage, error) {
		return nil, errors.New(rawFailure)
	})

	if job.Error == nil {
		t.Fatal("job has no error after failing")
	}
	if job.Error.Code != httpx.CodeInternal || job.Error.Message != "internal error" {
		t.Fatalf("stored error = %+v, want INTERNAL / \"internal error\"", job.Error)
	}
	if !job.Error.Retryable {
		t.Errorf("bare handler error must stay retryable in the row: %+v", job.Error)
	}
	if raw := storedErrorJSON(t, q, job.ID); strings.Contains(raw, "sqlite") || strings.Contains(raw, "/var/lib") {
		t.Fatalf("error_json leaked the raw detail: %s", raw)
	}
	if !strings.Contains(logs.String(), rawFailure) {
		t.Errorf("server log lost the original detail; got %s", logs.String())
	}

	code, body := getJobView(t, q, "app-a", job.ID)
	if code != 200 {
		t.Fatalf("GET status = %d body = %s", code, body)
	}
	for _, leak := range []string{"sqlite", "/var/lib"} {
		if strings.Contains(body, leak) {
			t.Fatalf("GET /jobs body leaked %q: %s", leak, body)
		}
	}
	var view struct {
		Error *httpx.Problem `json:"error"`
	}
	if err := json.Unmarshal([]byte(body), &view); err != nil {
		t.Fatal(err)
	}
	if view.Error == nil || view.Error.Code != httpx.CodeInternal || view.Error.Message != "internal error" {
		t.Fatalf("served error = %+v", view.Error)
	}
}

// A deliberate, user-facing Problem message is kept unchanged.
func TestNonInternalProblemMessageIsKept(t *testing.T) {
	q := newLiveQueue(t)
	insertApp(t, q.db, "app-a")

	const want = "widget wid-7 not found"
	_, job := failingRunner(t, q, "t.notfound", func(context.Context, *Job) (json.RawMessage, error) {
		return nil, httpx.Errorf(httpx.CodeNotFound, want)
	})
	if job.State != StateFailed {
		t.Fatalf("state = %s, want failed", job.State)
	}
	if job.Error == nil || job.Error.Code != httpx.CodeNotFound || job.Error.Message != want {
		t.Fatalf("stored error = %+v, want NOT_FOUND / %q", job.Error, want)
	}

	code, body := getJobView(t, q, "app-a", job.ID)
	if code != 200 || !strings.Contains(body, want) {
		t.Fatalf("GET status = %d body = %s, want the deliberate message kept", code, body)
	}
}

// Rows persisted before the fix still carry raw text in error_json; every view must mask them.
func TestLegacyInternalRowMaskedOnRead(t *testing.T) {
	q, _ := newQueue(t)
	db := q.db
	insertApp(t, db, "app-a")
	job := mustSubmit(t, q, "app-a", "dev-1", "research.run", "k-legacy", `{}`)

	legacy := `{"code":"INTERNAL","message":"exec /opt/smush/bin/tool exit 1: pq: relation jobs_pkey` +
		` in /var/lib/smush/db.sqlite","retryable":false,"details":{"cmd":"podman run"}}`
	if _, err := db.Exec(`UPDATE jobs SET state = ?, error_json = ? WHERE id = ?`,
		string(StateFailed), legacy, job.ID); err != nil {
		t.Fatal(err)
	}

	// The queue itself still hands the operator the stored row unchanged.
	if got := get(t, q, "app-a", job.ID); got.Error == nil || !strings.Contains(got.Error.Message, "/opt/smush") {
		t.Fatalf("stored row was rewritten: %+v", got.Error)
	}

	code, body := getJobView(t, q, "app-a", job.ID)
	if code != 200 {
		t.Fatalf("GET status = %d body = %s", code, body)
	}
	for _, leak := range []string{"/opt/smush", "/var/lib", "podman", "pq:"} {
		if strings.Contains(body, leak) {
			t.Fatalf("GET /jobs leaked %q: %s", leak, body)
		}
	}
	if !strings.Contains(body, `"message":"internal error"`) {
		t.Fatalf("GET /jobs body = %s", body)
	}

	_, listBody := do(t, newHandler(q), apiCall{method: http.MethodGet, path: "/apps/app-a/jobs", actor: adminActor})
	for _, leak := range []string{"/opt/smush", "podman"} {
		if strings.Contains(listBody, leak) {
			t.Fatalf("GET /apps/{id}/jobs leaked %q: %s", leak, listBody)
		}
	}
}

// Direct unit coverage of the normaliser, including the code-less Problem and the dropped
// INTERNAL details.
func TestToProblemMasksInternalButKeepsOthers(t *testing.T) {
	logs := &lockedBuffer{}
	log := slog.New(slog.NewTextHandler(logs, nil))

	got := toProblem(&httpx.Problem{Code: httpx.CodeInternal, Message: rawFailure,
		Details: map[string]any{"path": "/var/lib/x"}}, log)
	if got.Code != httpx.CodeInternal || got.Message != "internal error" || got.Details != nil {
		t.Fatalf("internal problem = %+v", got)
	}

	got = toProblem(&httpx.Problem{Message: rawFailure}, log)
	if got.Code != httpx.CodeInternal || got.Message != "internal error" {
		t.Fatalf("code-less problem = %+v", got)
	}

	got = toProblem(&httpx.Problem{Code: httpx.CodeIncompatible, Message: "app rejected the payload"}, log)
	if got.Message != "app rejected the payload" {
		t.Fatalf("non-internal problem = %+v", got)
	}

	if !strings.Contains(logs.String(), rawFailure) {
		t.Errorf("original detail was not logged: %s", logs.String())
	}
	if strings.Contains(logs.String(), "app rejected") {
		t.Errorf("non-internal message should not need the internal log: %s", logs.String())
	}
}
