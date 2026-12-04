package preview

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/httpx"
)

// Tests for the debug-command relay itself: queueing rules, the two delivery queues, long-poll
// bounds and which results may be accepted. Uses the fixture in coverage2_test.go.

// ---------- command relay ----------

func TestCommandRejectsInvalidBodiesBeforeQueueing(t *testing.T) {
	e := c2New(t)
	e.session("sess-a", "app-a", 1, "active", e.clk.Now().Add(time.Hour))
	call := func(body string) error {
		return e.svc.command(httptest.NewRecorder(), e.req(http.MethodPost, "http://localhost/", "sess-a", body, e.dev()))
	}
	for name, body := range map[string]string{
		"empty body":         "",
		"not json":           `{`,
		"unknown field":      `{"command":"snapshot","extra":1}`,
		"unknown command":    `{"command":"rm-rf"}`,
		"missing command":    `{"args":{}}`,
		"tap without ref":    `{"command":"tap","args":{}}`,
		"bad ref":            `{"command":"tap","args":{"ref":"xyz1"}}`,
		"long ref":           `{"command":"tap","args":{"ref":"e123456"}}`,
		"input without text": `{"command":"input","args":{"ref":"e1"}}`,
		"input long text":    `{"command":"input","args":{"ref":"e1","text":"` + strings.Repeat("x", 4097) + `"}}`,
		"bad direction":      `{"command":"scroll","args":{"ref":"e1","direction":"sideways"}}`,
		"eval empty code":    `{"command":"eval","args":{"code":""}}`,
		"eval long code":     `{"command":"eval","args":{"code":"` + strings.Repeat("y", 65537) + `"}}`,
		"timeout too big":    `{"command":"wait","args":{"timeoutMs":30001}}`,
		"timeout too small":  `{"command":"wait","args":{"timeoutMs":0}}`,
		"timeout not number": `{"command":"wait","args":{"timeoutMs":"fast"}}`,
	} {
		if code := c2problem(t, call(body)).Code; code != httpx.CodeInvalidArgument {
			t.Fatalf("command %s = %s, want INVALID_ARGUMENT", name, code)
		}
	}
	// Rejections happen before the INSERT, so the queue stays empty.
	if n := e.countRows(`SELECT count(*) FROM debug_commands`); n != 0 {
		t.Fatalf("rejected commands queued %d rows, want 0", n)
	}
	// The same bounds hold for a caller whose app restriction passes: order of checks is session,
	// actor, body.
	if code := c2problem(t, e.svc.command(httptest.NewRecorder(), e.req(http.MethodPost, "http://localhost/", "missing", `{"command":"snapshot"}`, e.dev()))).Code; code != httpx.CodeNotFound {
		t.Fatalf("command on an unknown session = %s, want NOT_FOUND", code)
	}
}

func TestCommandWithNoDriverExpiresTheRow(t *testing.T) {
	e := c2New(t)
	e.session("sess-a", "app-a", 1, "active", e.clk.Now().Add(time.Hour))
	rec := httptest.NewRecorder()
	err := e.svc.command(rec, e.req(http.MethodPost, "http://localhost/", "sess-a", `{"command":"snapshot","args":{"timeoutMs":1}}`, e.dev()))
	p := c2problem(t, err)
	if p.Code != httpx.CodeTimeout {
		t.Fatalf("command with no driver = %s, want TIMEOUT", p.Code)
	}
	if !p.Retryable {
		t.Fatal("a TIMEOUT problem must be marked retryable")
	}
	if !strings.Contains(p.Message, "http://localhost/#/preview/sess-a") {
		t.Fatalf("the timeout message should name the console URL, got %q", p.Message)
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("a timed-out command wrote a body: %q", rec.Body.String())
	}
	// The queued row is marked expired instead of lying around as pending, and carries no result.
	var id string
	if err = e.db.QueryRow(`SELECT id FROM debug_commands WHERE session_id='sess-a'`).Scan(&id); err != nil {
		t.Fatalf("the command was not queued: %v", err)
	}
	if status, result, ok := e.rowStatusResult(id); !ok || status != "expired" || result != "" {
		t.Fatalf("command row after the timeout = %q/%q/%v, want expired/empty/true", status, result, ok)
	}
}

func TestCommandRelayDeliversFailedAndEmptyResults(t *testing.T) {
	e := c2New(t)
	e.session("sess-a", "app-a", 1, "active", e.clk.Now().Add(time.Hour))

	// A failing driver answer comes back under "error", never under "result".
	done := make(chan error, 1)
	rec := httptest.NewRecorder()
	go func() {
		done <- e.svc.command(rec, e.req(http.MethodPost, "http://localhost/", "sess-a", `{"command":"tap","args":{"ref":"e7","timeoutMs":30000}}`, e.dev()))
	}()
	claimed := e.claim("sess-a", false)
	if claimed["command"] != "tap" {
		t.Fatalf("delivered command = %v, want tap", claimed["command"])
	}
	if args, _ := claimed["args"].(map[string]any); args["ref"] != "e7" {
		t.Fatalf("delivered args = %v, want ref e7", claimed["args"])
	}
	id, _ := claimed["id"].(string)
	if err := e.svc.result(httptest.NewRecorder(), e.req(http.MethodPost, "http://localhost/", "sess-a",
		`{"commandId":"`+id+`","ok":false,"error":{"code":"TIMEOUT","message":"element not hittable"}}`, e.dev())); err != nil {
		t.Fatalf("reporting a failure: %v", err)
	}
	if err := c2join(t, done); err != nil {
		t.Fatalf("command returned %v", err)
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out["status"] != "failed" || out["id"] != id {
		t.Fatalf("command response = %v", out)
	}
	if _, present := out["result"]; present {
		t.Fatalf("a failed command carried a result key: %v", out)
	}
	if errObj, _ := out["error"].(map[string]any); errObj["message"] != "element not hittable" {
		t.Fatalf("failed command error payload = %v", out["error"])
	}
	if status, result, ok := e.rowStatusResult(id); !ok || status != "failed" || !strings.Contains(result, "element not hittable") {
		t.Fatalf("persisted failure row = %q/%q", status, result)
	}

	// A successful result with no payload is stored and echoed as JSON null.
	done = make(chan error, 1)
	rec = httptest.NewRecorder()
	go func() {
		done <- e.svc.command(rec, e.req(http.MethodPost, "http://localhost/", "sess-a", `{"command":"logs","args":{"timeoutMs":30000}}`, e.dev()))
	}()
	claimed = e.claim("sess-a", false)
	id, _ = claimed["id"].(string)
	if err := e.svc.result(httptest.NewRecorder(), e.req(http.MethodPost, "http://localhost/", "sess-a",
		`{"commandId":"`+id+`","ok":true}`, e.dev())); err != nil {
		t.Fatalf("reporting an empty success: %v", err)
	}
	if err := c2join(t, done); err != nil {
		t.Fatalf("logs command returned %v", err)
	}
	out = map[string]any{}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out["status"] != "done" || out["result"] != nil {
		t.Fatalf("empty success response = %v, want status done and a null result", out)
	}
	if status, result, ok := e.rowStatusResult(id); !ok || status != "done" || result != "null" {
		t.Fatalf("persisted empty success = %q/%q, want done/null", status, result)
	}
}

// claim waits for a queued command to appear and returns the first one this queue can pick up.
func (e *c2env) claim(sessionID string, driver bool) map[string]any {
	e.t.Helper()
	var out map[string]any
	c2wait(e.t, func() bool {
		rec := httptest.NewRecorder()
		handler := e.svc.next
		if driver {
			handler = e.svc.driverNext
		}
		if err := handler(rec, e.req(http.MethodGet, "http://localhost/?wait=0", sessionID, "", e.dev())); err != nil {
			e.t.Fatalf("poll with wait=0: %v", err)
		}
		if rec.Code != http.StatusOK {
			return false
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			e.t.Fatalf("decode the claimed command %q: %v", rec.Body.String(), err)
		}
		return true
	})
	return out
}

func TestCommandStopsWhenSessionClosesOrRequestCancels(t *testing.T) {
	e := c2New(t)
	e.session("sess-a", "app-a", 1, "active", e.clk.Now().Add(time.Hour))
	e.session("sess-b", "app-b", 1, "active", e.clk.Now().Add(time.Hour))

	// Closing the preview session mid-command unblocks the long wait with NOT_FOUND.
	done := make(chan error, 1)
	go func() {
		done <- e.svc.command(httptest.NewRecorder(), e.req(http.MethodPost, "http://localhost/", "sess-a",
			`{"command":"snapshot","args":{"timeoutMs":30000}}`, e.dev()))
	}()
	c2wait(e.t, func() bool { return e.countRows(`SELECT count(*) FROM debug_commands WHERE session_id='sess-a'`) == 1 })
	time.Sleep(60 * time.Millisecond) // let the handler reach its wait loop, so close interrupts a poll
	if err := e.svc.close(httptest.NewRecorder(), e.req(http.MethodPost, "http://localhost/", "sess-a", "", e.dev())); err != nil {
		t.Fatalf("close during command: %v", err)
	}
	if code := c2problem(t, c2join(t, done)).Code; code != httpx.CodeNotFound {
		t.Fatalf("command interrupted by close = %s, want NOT_FOUND", code)
	}
	// The abandoned command is left pending: no result was invented for it.
	if status, result, ok := e.rowStatusResult(c2sessionCommandID(e.t, e.db, "sess-a")); !ok || status != "pending" || result != "" {
		t.Fatalf("abandoned command = %q/%q/%v, want pending/empty", status, result, ok)
	}

	// A client that hangs up gets its own context error back, not a fabricated TIMEOUT. The session
	// here stays active, so the only way the handler can return is through the cancelled request.
	ctx, cancel := context.WithCancel(context.Background())
	done = make(chan error, 1)
	go func() {
		r := e.req(http.MethodPost, "http://localhost/", "sess-b", `{"command":"snapshot","args":{"timeoutMs":30000}}`, nil).WithContext(httpx.WithActor(ctx, e.dev()))
		done <- e.svc.command(httptest.NewRecorder(), r)
	}()
	c2wait(e.t, func() bool { return e.countRows(`SELECT count(*) FROM debug_commands WHERE session_id='sess-b'`) == 1 })
	time.Sleep(60 * time.Millisecond) // cancel inside the wait, not before the handler starts
	cancel()
	err := c2join(t, done)
	if !errors.Is(err, context.Canceled) {
		var p *httpx.Problem
		if errors.As(err, &p) {
			t.Fatalf("a cancelled command surfaced %s (%v), want the raw context error", p.Code, err)
		}
		t.Fatalf("cancelled command = %v, want context.Canceled", err)
	}
}

func c2sessionCommandID(t *testing.T, db *sql.DB, sessionID string) string {
	t.Helper()
	var id string
	if err := db.QueryRow(`SELECT id FROM debug_commands WHERE session_id=? ORDER BY created_at,id LIMIT 1`, sessionID).Scan(&id); err != nil {
		t.Fatalf("no command row queued for %s: %v", sessionID, err)
	}
	return id
}

// ---------- poll (next / driver-next) ----------

func TestPollRequiresBrowserSessionAndBoundedWait(t *testing.T) {
	e := c2New(t)
	e.session("sess-a", "app-a", 1, "active", e.clk.Now().Add(time.Hour))
	noSession := &httpx.Actor{Kind: httpx.ActorAdmin, ID: e.admin, Scopes: []string{"dev"}}
	for name, handler := range map[string]func(http.ResponseWriter, *http.Request) error{"next": e.svc.next, "driverNext": e.svc.driverNext} {
		if code := c2problem(t, handler(httptest.NewRecorder(), e.req(http.MethodGet, "http://localhost/?wait=0", "sess-a", "", noSession))).Code; code != httpx.CodeForbidden {
			t.Fatalf("%s without a browser session = %s, want FORBIDDEN", name, code)
		}
		if code := c2problem(t, handler(httptest.NewRecorder(), e.req(http.MethodGet, "http://localhost/?wait=0", "missing", "", e.dev()))).Code; code != httpx.CodeNotFound {
			t.Fatalf("%s for an unknown session = %s, want NOT_FOUND", name, code)
		}
		for _, wait := range []string{"abc", "-1", "26", "1e3", "%201", "0x1", "99999999999999999999"} {
			if code := c2problem(t, handler(httptest.NewRecorder(), e.req(http.MethodGet, "http://localhost/?wait="+wait, "sess-a", "", e.dev()))).Code; code != httpx.CodeInvalidArgument {
				t.Fatalf("%s wait=%q = %s, want INVALID_ARGUMENT", name, wait, code)
			}
		}
		// The zero bound is accepted and means "do not wait at all".
		rec := httptest.NewRecorder()
		if err := handler(rec, e.req(http.MethodGet, "http://localhost/?wait=0", "sess-a", "", e.dev())); err != nil {
			t.Fatalf("%s wait=0: %v", name, err)
		}
		if rec.Code != http.StatusNoContent {
			t.Fatalf("%s wait=0 status = %d, want 204", name, rec.Code)
		}
	}
}

func TestPollSeparatesDriverAndPreviewQueues(t *testing.T) {
	e := c2New(t)
	e.session("sess-a", "app-a", 1, "active", e.clk.Now().Add(time.Hour))
	e.commandRow("cmd-shot", "sess-a", "screenshot", `{"format":"png"}`, "pending")
	e.commandRow("cmd-snap", "sess-a", "snapshot", `{"depth":2}`, "pending")

	// driver-next only claims screenshot commands.
	rec := httptest.NewRecorder()
	if err := e.svc.driverNext(rec, e.req(http.MethodGet, "http://localhost/?wait=0", "sess-a", "", e.dev())); err != nil {
		t.Fatalf("driverNext: %v", err)
	}
	var claimed map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &claimed); err != nil {
		t.Fatalf("driverNext body %q: %v", rec.Body.String(), err)
	}
	if claimed["id"] != "cmd-shot" || claimed["command"] != "screenshot" {
		t.Fatalf("driverNext claimed %v, want cmd-shot/screenshot", claimed)
	}
	if args, _ := claimed["args"].(map[string]any); args["format"] != "png" {
		t.Fatalf("driverNext args = %v", claimed["args"])
	}
	// The claim is persisted, so the same row is never handed out twice.
	if status, _, _ := e.rowStatusResult("cmd-shot"); status != "delivered" {
		t.Fatalf("claimed screenshot status = %q, want delivered", status)
	}
	rec = httptest.NewRecorder()
	if err := e.svc.driverNext(rec, e.req(http.MethodGet, "http://localhost/?wait=0", "sess-a", "", e.dev())); err != nil || rec.Code != http.StatusNoContent {
		t.Fatalf("driverNext re-claimed a delivered command (err=%v status=%d)", err, rec.Code)
	}
	// The preview-page queue sees the non-screenshot command instead, and the screenshot row stays
	// delivered rather than being re-issued.
	rec = httptest.NewRecorder()
	if err := e.svc.next(rec, e.req(http.MethodGet, "http://localhost/?wait=0", "sess-a", "", e.dev())); err != nil {
		t.Fatalf("next: %v", err)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &claimed); err != nil {
		t.Fatal(err)
	}
	if claimed["id"] != "cmd-snap" {
		t.Fatalf("next claimed %v, want cmd-snap", claimed)
	}
	if status, _, _ := e.rowStatusResult("cmd-snap"); status != "delivered" {
		t.Fatalf("claimed snapshot status = %q, want delivered", status)
	}
	if status, _, _ := e.rowStatusResult("cmd-shot"); status != "delivered" {
		t.Fatalf("screenshot status = %q, want delivered", status)
	}
}

func TestPollClaimsOldestPendingCommandFirst(t *testing.T) {
	e := c2New(t)
	e.session("sess-a", "app-a", 1, "active", e.clk.Now().Add(time.Hour))
	if _, err := e.db.Exec(`INSERT INTO debug_commands(id,session_id,command,args_json,status,created_at,updated_at) VALUES
		('cmd-old','sess-a','tap','{"ref":"e1"}','pending','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z'),
		('cmd-new','sess-a','tap','{"ref":"e2"}','pending','2026-01-02T00:00:00Z','2026-01-02T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	if err := e.svc.next(rec, e.req(http.MethodGet, "http://localhost/?wait=0", "sess-a", "", e.dev())); err != nil {
		t.Fatalf("next: %v", err)
	}
	var claimed map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &claimed); err != nil {
		t.Fatal(err)
	}
	if claimed["id"] != "cmd-old" {
		t.Fatalf("next claimed %v, want the oldest pending command", claimed)
	}
	if args, _ := claimed["args"].(map[string]any); args["ref"] != "e1" {
		t.Fatalf("claimed args = %v", claimed["args"])
	}
}

func TestPollRejectsCorruptArgsWithoutDeliveringThem(t *testing.T) {
	e := c2New(t)
	e.session("sess-a", "app-a", 1, "active", e.clk.Now().Add(time.Hour))
	e.commandRow("cmd-bad", "sess-a", "eval", `{"code": `, "pending")
	err := e.svc.next(httptest.NewRecorder(), e.req(http.MethodGet, "http://localhost/?wait=0", "sess-a", "", e.dev()))
	if err == nil {
		t.Fatal("poll delivered a command whose args_json is corrupt")
	}
	var p *httpx.Problem
	if errors.As(err, &p) {
		t.Fatalf("corrupt args surfaced as %s, want the raw decode error", p.Code)
	}
	// The claim already flipped the row to delivered, so the corrupt command is consumed instead of
	// wedging the queue at the head forever.
	if status, _, _ := e.rowStatusResult("cmd-bad"); status != "delivered" {
		t.Fatalf("corrupt command status = %q, want delivered", status)
	}
}

func TestPollLongWaitUnblocksOnCloseAndCancel(t *testing.T) {
	e := c2New(t)
	e.session("sess-a", "app-a", 1, "active", e.clk.Now().Add(time.Hour))
	e.session("sess-b", "app-b", 1, "active", e.clk.Now().Add(time.Hour))

	done := make(chan error, 1)
	go func() {
		done <- e.svc.next(httptest.NewRecorder(), e.req(http.MethodGet, "http://localhost/?wait=25", "sess-a", "", e.dev()))
	}()
	time.Sleep(60 * time.Millisecond) // let the long poll enter its loop before the close interrupts it
	if err := e.svc.close(httptest.NewRecorder(), e.req(http.MethodPost, "http://localhost/", "sess-a", "", e.dev())); err != nil {
		t.Fatalf("close during a long poll: %v", err)
	}
	if code := c2problem(t, c2join(t, done)).Code; code != httpx.CodeNotFound {
		t.Fatalf("long poll interrupted by close = %s, want NOT_FOUND", code)
	}

	// A hung-up client sees its own context error.
	ctx, cancel := context.WithCancel(context.Background())
	done = make(chan error, 1)
	go func() {
		r := e.req(http.MethodGet, "http://localhost/?wait=25", "sess-b", "", nil).WithContext(httpx.WithActor(ctx, e.dev()))
		done <- e.svc.next(httptest.NewRecorder(), r)
	}()
	c2wait(e.t, func() bool { return e.sessionActive("sess-b") })
	time.Sleep(60 * time.Millisecond) // cancel while the poll is parked, not before it starts
	cancel()
	if err := c2join(t, done); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled long poll = %v, want context.Canceled", err)
	}
	// Once closed, a poll is refused immediately instead of waiting out its window.
	if code := c2problem(t, e.svc.next(httptest.NewRecorder(), e.req(http.MethodGet, "http://localhost/?wait=25", "sess-a", "", e.dev()))).Code; code != httpx.CodeNotFound {
		t.Fatalf("poll on a closed session = %s, want NOT_FOUND", code)
	}
}

func (e *c2env) sessionActive(id string) bool {
	e.t.Helper()
	var status string
	if err := e.db.QueryRow(`SELECT status FROM preview_sessions WHERE id=?`, id).Scan(&status); err != nil {
		return false
	}
	return status == "active"
}

// ---------- result ----------

func TestResultAcceptsOnlyDeliveredCommandsOfItsOwnSession(t *testing.T) {
	e := c2New(t)
	e.session("sess-a", "app-a", 1, "active", e.clk.Now().Add(time.Hour))
	e.commandRow("cmd-pending", "sess-a", "tap", `{"ref":"e1"}`, "pending")

	report := func(body string, id string) error {
		return e.svc.result(httptest.NewRecorder(), e.req(http.MethodPost, "http://localhost/", id, body, e.dev()))
	}
	if code := c2problem(t, report(`{"commandId":"cmd-unknown","ok":true,"result":1}`, "sess-a")).Code; code != httpx.CodeNotFound {
		t.Fatalf("result for an unknown command = %s, want NOT_FOUND", code)
	}
	// A command the driver never claimed stays pending: results cannot skip the delivery step.
	if code := c2problem(t, report(`{"commandId":"cmd-pending","ok":true,"result":1}`, "sess-a")).Code; code != httpx.CodeNotFound {
		t.Fatalf("result for a pending command = %s, want NOT_FOUND", code)
	}
	if status, result, ok := e.rowStatusResult("cmd-pending"); !ok || status != "pending" || result != "" {
		t.Fatalf("pending command after a rejected result = %q/%q/%v", status, result, ok)
	}
	// A finished command cannot be overwritten (double-report guard).
	e.commandRow("cmd-done", "sess-a", "tap", `{"ref":"e2"}`, "done")
	if _, err := e.db.Exec(`UPDATE debug_commands SET result_json='{"first":true}' WHERE id='cmd-done'`); err != nil {
		t.Fatal(err)
	}
	if code := c2problem(t, report(`{"commandId":"cmd-done","ok":true,"result":{"second":true}}`, "sess-a")).Code; code != httpx.CodeNotFound {
		t.Fatalf("result for a finished command = %s, want NOT_FOUND", code)
	}
	if _, result, _ := e.rowStatusResult("cmd-done"); result != `{"first":true}` {
		t.Fatalf("the finished command's result was overwritten with %q", result)
	}
	// An expired command is equally unreportable.
	e.commandRow("cmd-expired", "sess-a", "tap", `{}`, "expired")
	if code := c2problem(t, report(`{"commandId":"cmd-expired","ok":true,"result":1}`, "sess-a")).Code; code != httpx.CodeNotFound {
		t.Fatalf("result for an expired command = %s, want NOT_FOUND", code)
	}
	// Malformed bodies are refused before touching the queue.
	for name, body := range map[string]string{
		"empty":       "",
		"not json":    `[`,
		"unknown key": `{"commandId":"cmd-pending","ok":true,"extra":1}`,
		"id type":     `{"commandId":5,"ok":true}`,
		"ok type":     `{"commandId":"cmd-pending","ok":"yes"}`,
	} {
		if code := c2problem(t, report(body, "sess-a")).Code; code != httpx.CodeInvalidArgument {
			t.Fatalf("result with %s body = %s, want INVALID_ARGUMENT", name, code)
		}
	}
	// A dev token that is not a browser session cannot report results.
	devToken := &httpx.Actor{Kind: httpx.ActorAdmin, ID: e.admin, Scopes: []string{"dev"}}
	if code := c2problem(t, e.svc.result(httptest.NewRecorder(), e.req(http.MethodPost, "http://localhost/", "sess-a",
		`{"commandId":"cmd-pending","ok":true}`, devToken))).Code; code != httpx.CodeForbidden {
		t.Fatalf("result without a browser session = %s, want FORBIDDEN", code)
	}
	// Unknown session id.
	if code := c2problem(t, e.svc.result(httptest.NewRecorder(), e.req(http.MethodPost, "http://localhost/", "nope",
		`{"commandId":"cmd-pending","ok":true}`, e.dev()))).Code; code != httpx.CodeNotFound {
		t.Fatalf("result on an unknown session = %s, want NOT_FOUND", code)
	}
}

func TestResultFailurePayloadDefaultsToNull(t *testing.T) {
	e := c2New(t)
	e.session("sess-a", "app-a", 1, "active", e.clk.Now().Add(time.Hour))
	e.commandRow("cmd-wait", "sess-a", "wait", `{"timeoutMs":29000}`, "delivered")
	rec := httptest.NewRecorder()
	// ok:false with no error payload still records a failure, storing null as the detail.
	if err := e.svc.result(rec, e.req(http.MethodPost, "http://localhost/", "sess-a", `{"commandId":"cmd-wait","ok":false}`, e.dev())); err != nil {
		t.Fatalf("reporting a failure without a payload: %v", err)
	}
	if body := rec.Body.String(); !strings.Contains(body, `"accepted":true`) {
		t.Fatalf("accepted body = %q", body)
	}
	if status, result, _ := e.rowStatusResult("cmd-wait"); status != "failed" || result != "null" {
		t.Fatalf("failure-without-payload row = %q/%q, want failed/null", status, result)
	}
	// A second report for the same command is refused, which also proves the row left 'delivered'.
	if code := c2problem(t, e.svc.result(httptest.NewRecorder(), e.req(http.MethodPost, "http://localhost/", "sess-a",
		`{"commandId":"cmd-wait","ok":false}`, e.dev()))).Code; code != httpx.CodeNotFound {
		t.Fatalf("duplicate result = %s, want NOT_FOUND", code)
	}
}
