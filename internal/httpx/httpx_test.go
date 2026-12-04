package httpx_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/obs"
)

// fakeToken is synthetic (obviously not a real credential) and credential-shaped, so it exercises
// the obs redactor on the server-side log line.
const fakeToken = "smush_adm_" + "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"

const internalDetail = "deploy: open /var/lib/smush/x.db: SQLITE_CONSTRAINT " + fakeToken

// call renders err through WriteError with a redacting logger and a request id on the request
// context; returns the recorder and the captured log.
func call(t *testing.T, err error) (*httptest.ResponseRecorder, *bytes.Buffer) {
	t.Helper()
	logBuf := &bytes.Buffer{}
	ctx := httpx.WithRequestID(context.Background(), "req-42")
	ctx = httpx.WithLogger(ctx, obs.NewLogger(logBuf, slog.LevelDebug))
	r := httptest.NewRequest(http.MethodPost, "/api/v1/releases/sync", nil).WithContext(ctx)
	w := httptest.NewRecorder()
	httpx.WriteError(w, r, err)
	return w, logBuf
}

func decodeError(t *testing.T, w *httptest.ResponseRecorder) (httpx.Problem, string) {
	t.Helper()
	var env struct {
		Error     httpx.Problem `json:"error"`
		RequestID string        `json:"requestId"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode body %q: %v", w.Body.String(), err)
	}
	return env.Error, env.RequestID
}

func TestWriteErrorMasksInternalProblemDetail(t *testing.T) {
	// The leak the fix targets: ~150 sites build Errorf(CodeInternal, "%v", err).
	p := httpx.Errorf(httpx.CodeInternal, "%v", errors.New(internalDetail))
	if !strings.Contains(p.Message, "SQLITE_CONSTRAINT") {
		t.Fatalf("Errorf should keep the message for the log, got %q", p.Message)
	}
	w, logBuf := call(t, p)

	if w.Code != http.StatusInternalServerError {
		t.Errorf("status = %d, want 500", w.Code)
	}
	got, reqID := decodeError(t, w)
	if got.Code != httpx.CodeInternal {
		t.Errorf("code = %q, want INTERNAL", got.Code)
	}
	if got.Message != "internal error" {
		t.Errorf("message = %q, want the generic text", got.Message)
	}
	if len(got.Details) != 0 {
		t.Errorf("details = %v, want none", got.Details)
	}
	if got.Retryable {
		t.Error("retryable = true, want false")
	}
	if reqID != "req-42" {
		t.Errorf("requestId = %q, want req-42", reqID)
	}
	for _, leak := range []string{"/var/lib/smush", "SQLITE_CONSTRAINT", "deploy:", fakeToken} {
		if strings.Contains(w.Body.String(), leak) {
			t.Errorf("body leaks %q: %s", leak, w.Body.String())
		}
	}

	line := logBuf.String()
	if !strings.Contains(line, "open /var/lib/smush/x.db: SQLITE_CONSTRAINT") {
		t.Errorf("log line missing the original message: %s", line)
	}
	if !strings.Contains(line, `"level":"ERROR"`) {
		t.Errorf("log line not at error level: %s", line)
	}
	if !strings.Contains(line, "req-42") {
		t.Errorf("log line missing request id: %s", line)
	}
	// Redaction ran (the logger came from obs): the token is masked in the log, path is not.
	if strings.Contains(line, fakeToken) || !strings.Contains(line, "[redacted]") {
		t.Errorf("log line not redacted: %s", line)
	}
}

func TestWriteErrorMasksNonProblemError(t *testing.T) {
	cause := errors.New("podman run failed: exit status 125, /run/user/1000/containers")
	w, logBuf := call(t, cause)
	if w.Code != http.StatusInternalServerError {
		t.Errorf("status = %d, want 500", w.Code)
	}
	got, _ := decodeError(t, w)
	if got.Code != httpx.CodeInternal || got.Message != "internal error" {
		t.Errorf("problem = %+v, want INTERNAL / internal error", got)
	}
	if strings.Contains(w.Body.String(), "podman") {
		t.Errorf("body leaks cause: %s", w.Body.String())
	}
	if !strings.Contains(logBuf.String(), "podman run failed") {
		t.Errorf("log missing cause: %s", logBuf.String())
	}
}

func TestWriteErrorInternalWithoutDetailIsNotLoggedTwice(t *testing.T) {
	// Panic recovery already logs the panic and writes a generic INTERNAL problem.
	w, logBuf := call(t, httpx.Errorf(httpx.CodeInternal, "internal error"))
	if got, _ := decodeError(t, w); got.Message != "internal error" {
		t.Errorf("message = %q", got.Message)
	}
	if logBuf.Len() != 0 {
		t.Errorf("unexpected log records: %s", logBuf.String())
	}
}

func TestWriteErrorKeepsNonInternalMessages(t *testing.T) {
	cases := []struct {
		problem *httpx.Problem
		status  int
		message string
	}{
		{httpx.Errorf(httpx.CodeInvalidArgument, "invalid JSON body: %v", errors.New("unknown field \"ttlSeconds\"")), http.StatusBadRequest, "invalid JSON body: unknown field \"ttlSeconds\""},
		{httpx.Errorf(httpx.CodeNotFound, "release %s not found", "rel_1"), http.StatusNotFound, "release rel_1 not found"},
		{httpx.Errorf(httpx.CodeDenied, "missing required scope %q", "apps:write"), http.StatusForbidden, `missing required scope "apps:write"`},
		{httpx.Errorf(httpx.CodeConflict, "duplicate app id %q", "notes"), http.StatusConflict, `duplicate app id "notes"`},
		{httpx.Errorf(httpx.CodeUnavailable, "podman backend: %v", errors.New("socket /run/podman/podman.sock refused")), http.StatusServiceUnavailable, "podman backend: socket /run/podman/podman.sock refused"},
		{httpx.Errorf(httpx.CodeTimeout, "deadline after %s", 5*time.Second), http.StatusGatewayTimeout, "deadline after 5s"},
	}
	for _, tc := range cases {
		w, logBuf := call(t, tc.problem)
		if w.Code != tc.status {
			t.Errorf("status = %d, want %d for %v", w.Code, tc.status, tc.problem)
		}
		got, _ := decodeError(t, w)
		if got.Message != tc.message {
			t.Errorf("message = %q, want %q", got.Message, tc.message)
		}
		if got.Code != tc.problem.Code {
			t.Errorf("code = %q, want %q", got.Code, tc.problem.Code)
		}
		if logBuf.Len() != 0 {
			t.Errorf("non-internal failure logged: %s", logBuf.String())
		}
	}
}

func TestWriteErrorDropsInternalDetails(t *testing.T) {
	p := httpx.Errorf(httpx.CodeInternal, "sql failed")
	p.Details = map[string]any{"constraint": "app_releases.app_id FK"}
	w, logBuf := call(t, p)
	if strings.Contains(w.Body.String(), "FK") {
		t.Errorf("body leaks details: %s", w.Body.String())
	}
	if !strings.Contains(logBuf.String(), "sql failed") {
		t.Errorf("log missing message: %s", logBuf.String())
	}
}

func TestLoggerResolutionAndContext(t *testing.T) {
	t.Cleanup(func() { httpx.SetLogger(nil) })
	httpx.SetLogger(nil)
	if httpx.Logger(context.Background()) != slog.Default() {
		t.Error("Logger without wiring should be slog.Default()")
	}
	process := obs.NewLogger(&bytes.Buffer{}, slog.LevelInfo)
	httpx.SetLogger(process)
	if httpx.Logger(context.Background()) != process {
		t.Error("SetLogger fallback not honoured")
	}
	ctxLog := obs.NewLogger(&bytes.Buffer{}, slog.LevelInfo)
	ctx := httpx.WithLogger(context.Background(), ctxLog)
	if httpx.Logger(ctx) != ctxLog {
		t.Error("ctx logger must win over the process fallback")
	}
	if httpx.Logger(httpx.WithLogger(ctx, nil)) != ctxLog {
		t.Error("WithLogger(nil) must be a no-op")
	}
}

func TestSetLoggerUsedWhenRequestHasNone(t *testing.T) {
	t.Cleanup(func() { httpx.SetLogger(nil) })
	buf := &bytes.Buffer{}
	httpx.SetLogger(obs.NewLogger(buf, slog.LevelDebug))
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/api/v1/apps", nil)
	httpx.WriteError(w, r, httpx.Errorf(httpx.CodeInternal, "stat %s: %v", "/var/lib/smush/objects/sha256/ab", errors.New("no such file")))
	if strings.Contains(w.Body.String(), "sha256") {
		t.Errorf("body leaked path: %s", w.Body.String())
	}
	if !strings.Contains(buf.String(), "no such file") {
		t.Errorf("SetLogger sink did not receive detail: %s", buf.String())
	}
}
