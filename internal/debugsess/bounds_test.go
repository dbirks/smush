package debugsess

// bounds_test.go pins the queue and lifetime fixes: a session holds at most maxPendingCommands
// outstanding commands (QUOTA beyond that, and expired/completed rows do not count), the result
// envelope must carry a boolean ok, and a session whose window has passed reads and closes as
// expired instead of staying 'active' forever. The fixtures, clock and handler-calling helpers are
// the ones coverage_test.go defines.

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/httpx"
)

// fill queues exactly n commands through the handler and returns their ids, oldest first.
func fill(t *testing.T, f *fx, sid string, n int) []string {
	t.Helper()
	ids := make([]string, 0, n)
	for i := 0; i < n; i++ {
		w, err := do(t, f.sv.command, "POST", "/", req{actor: adminAll(), sid: sid, body: `{"kind":"snapshot"}`})
		if err != nil {
			t.Fatalf("submit %d into %s: %v", i, sid, err)
		}
		if w.Code != http.StatusCreated {
			t.Fatalf("submit %d into %s: status %d, want 201", i, sid, w.Code)
		}
		ids = append(ids, stringOf(body(t, w)["id"]))
	}
	return ids
}

func problemOf(t *testing.T, err error) *httpx.Problem {
	t.Helper()
	var p *httpx.Problem
	if !errors.As(err, &p) || p == nil {
		t.Fatalf("got %v, want a problem", err)
	}
	return p
}

// ---------- (a) the queue has a bound ----------

func TestQueueBoundRejectsBeyondTheCap(t *testing.T) {
	f := newFixture(t)
	f.session(t, "b1", "app1", "dev-a", "active", time.Hour)
	f.session(t, "b2", "app2", "dev-a", "active", time.Hour)

	if ids := fill(t, f, "b1", maxPendingCommands); len(ids) != maxPendingCommands {
		t.Fatalf("queued %d commands, want the bound to allow exactly %d", len(ids), maxPendingCommands)
	}

	// The next submission is refused as QUOTA, the code the API maps to 429, and the message names
	// the limit. A refusal writes nothing.
	w, err := do(t, f.sv.command, "POST", "/", req{actor: adminAll(), sid: "b1", body: `{"kind":"tap","args":{"ref":"e1"}}`})
	assertCode(t, err, httpx.CodeQuota)
	if got := httpx.Status(httpx.CodeQuota); got != http.StatusTooManyRequests {
		t.Fatalf("QUOTA maps to %d, want 429", got)
	}
	if w.Body.Len() != 0 {
		t.Fatalf("a refused submission wrote a body: %s", w.Body)
	}
	if p := problemOf(t, err); !strings.Contains(p.Message, fmt.Sprint(maxPendingCommands)) {
		t.Fatalf("quota message %q does not name the limit", p.Message)
	}
	if n := f.count(t, `SELECT count(*) FROM debug_commands WHERE session_id='b1'`); n != maxPendingCommands {
		t.Fatalf("session holds %d rows after a refusal, want %d", n, maxPendingCommands)
	}

	// The bound is per session: a full queue does not silence another session on the same device.
	if _, err = do(t, f.sv.command, "POST", "/", req{actor: adminAll(), sid: "b2", body: `{"kind":"logs"}`}); err != nil {
		t.Fatalf("another session was blocked by b1's full queue: %v", err)
	}

	// A command the device took but never answered still owes an answer, so it keeps its slot.
	for i := 0; i < maxPendingCommands; i++ {
		if _, err = do(t, f.sv.next, "GET", "/?wait=0", req{actor: device("dev-a")}); err != nil {
			t.Fatalf("drain poll %d: %v", i, err)
		}
	}
	if n := f.count(t, `SELECT count(*) FROM debug_commands WHERE session_id='b1' AND status='delivered'`); n != maxPendingCommands {
		t.Fatalf("%d commands delivered, want %d", n, maxPendingCommands)
	}
	_, err = do(t, f.sv.command, "POST", "/", req{actor: adminAll(), sid: "b1", body: `{"kind":"logs"}`})
	assertCode(t, err, httpx.CodeQuota)

	// Completing one frees exactly one slot.
	var taken string
	if err := f.db.QueryRow(`SELECT id FROM debug_commands WHERE session_id='b1' AND status='delivered' ORDER BY created_at,id LIMIT 1`).Scan(&taken); err != nil {
		t.Fatal(err)
	}
	if _, err = do(t, f.sv.result, "POST", "/", req{actor: device("dev-a"), sid: "b1",
		body: `{"commandId":"` + taken + `","ok":true,"result":{"x":1}}`}); err != nil {
		t.Fatalf("answering a delivered command: %v", err)
	}
	if _, err = do(t, f.sv.command, "POST", "/", req{actor: adminAll(), sid: "b1", body: `{"kind":"logs"}`}); err != nil {
		t.Fatalf("a completed command did not free its slot: %v", err)
	}
	if _, err = do(t, f.sv.command, "POST", "/", req{actor: adminAll(), sid: "b1", body: `{"kind":"logs"}`}); err == nil {
		t.Fatal("the queue accepted a second command after only one slot was freed")
	}

	// A refusal is not a way around the app scope or the kind allowlist: those answers come first,
	// and the device's own poll of a full queue is unaffected.
	_, err = do(t, f.sv.command, "POST", "/", req{actor: adminApps("app2"), sid: "b1", body: `{"kind":"logs"}`})
	assertCode(t, err, httpx.CodeForbidden)
	_, err = do(t, f.sv.command, "POST", "/", req{actor: adminAll(), sid: "b1", body: `{"kind":"eval"}`})
	assertCode(t, err, httpx.CodeInvalidArgument)
}

// TestStalePendingCommandsExpireAndFreeTheirSlots mirrors the preview relay's expiry write: a command
// the device never picked up stops holding a queue slot, so a session whose host is not listening is
// refused at the bound and accepted again once its abandoned queue has aged out.
func TestStalePendingCommandsExpireAndFreeTheirSlots(t *testing.T) {
	f := newFixture(t)
	f.session(t, "st", "app1", "dev-a", "active", time.Hour)
	ids := fill(t, f, "st", maxPendingCommands)
	_, err := do(t, f.sv.command, "POST", "/", req{actor: adminAll(), sid: "st", body: `{"kind":"logs"}`})
	assertCode(t, err, httpx.CodeQuota)

	// Hand one to the device first: a delivered command is not aged out on the pending clock,
	// because the host may still be working on it.
	if _, err = do(t, f.sv.next, "GET", "/?wait=0", req{actor: device("dev-a")}); err != nil {
		t.Fatal(err)
	}
	f.advance(commandStaleAfter + time.Second)
	if _, err = do(t, f.sv.command, "POST", "/", req{actor: adminAll(), sid: "st", body: `{"kind":"logs"}`}); err != nil {
		t.Fatalf("an abandoned queue was never retired: %v", err)
	}
	if n := f.count(t, `SELECT count(*) FROM debug_commands WHERE session_id='st' AND status='expired'`); n != maxPendingCommands-1 {
		t.Fatalf("%d commands expired, want %d", n, maxPendingCommands-1)
	}
	if row, _ := f.command(t, ids[0]); row.Status.String != "delivered" {
		t.Fatalf("the delivered command became %q; only its session may expire it", row.Status.String)
	}
	// The abandoned ids read 'expired' to the console rather than 'pending' forever.
	w, err := do(t, f.sv.getCommand, "GET", "/?wait=1s", req{actor: adminAll(), sid: "st", cid: ids[3]})
	if err != nil {
		t.Fatal(err)
	}
	if got := body(t, w)["status"]; got != "expired" {
		t.Fatalf("a stale command read %v, want expired", got)
	}
	if _, ok := body(t, w)["result"]; ok {
		t.Fatalf("an expired command carried a payload: %v", body(t, w))
	}
}

// ---------- (b) the result envelope must carry a boolean ok ----------

func TestResultRequiresABooleanOK(t *testing.T) {
	f := newFixture(t)
	f.session(t, "ok", "app1", "dev-a", "active", time.Hour)
	f.queue(t, "one", "ok", "screenshot", "{}", "delivered", f.stamp())

	// The shape that used to be stored as a failure with a null payload, and the near-misses: none of
	// them is a result, so none of them reaches the database.
	for _, b := range []string{
		`{"commandId":"one"}`,
		`{"commandId":"one","ok":null}`,
		`{"commandId":"one","ok":"true"}`,
		`{"commandId":"one","ok":"yes"}`,
		`{"commandId":"one","ok":1}`,
		`{"commandId":"one","ok":{}}`,
		`{"commandId":"one","result":{"x":1}}`,
	} {
		_, err := do(t, f.sv.result, "POST", "/", req{actor: device("dev-a"), sid: "ok", body: b})
		assertCode(t, err, httpx.CodeInvalidArgument)
		if row, _ := f.command(t, "one"); row.Status.String != "delivered" || row.Result.Valid {
			t.Fatalf("%s was accepted and wrote state: %+v", b, row)
		}
	}

	// A real boolean still works, in both directions.
	if _, err := do(t, f.sv.result, "POST", "/", req{actor: device("dev-a"), sid: "ok",
		body: `{"commandId":"one","ok":true,"result":{"png":"AAAA"}}`}); err != nil {
		t.Fatalf("ok:true rejected: %v", err)
	}
	if row, _ := f.command(t, "one"); row.Status.String != "done" || row.Result.String != `{"png":"AAAA"}` {
		t.Fatalf("stored result = %+v", row)
	}
	f.queue(t, "two", "ok", "tap", "{}", "delivered", f.stamp())
	if _, err := do(t, f.sv.result, "POST", "/", req{actor: device("dev-a"), sid: "ok",
		body: `{"commandId":"two","ok":false,"error":{"code":"UNAVAILABLE"}}`}); err != nil {
		t.Fatalf("ok:false rejected: %v", err)
	}
	if row, _ := f.command(t, "two"); row.Status.String != "failed" || row.Result.String != `{"code":"UNAVAILABLE"}` {
		t.Fatalf("stored failure = %+v", row)
	}
}

// ---------- (d) a passed window is real ----------

func TestLapsedWindowIsRecordedAndClosesAsRevoked(t *testing.T) {
	f := newFixture(t)
	f.session(t, "l-a", "app1", "dev-a", "active", -time.Minute)  // window gone, row still 'active'
	f.session(t, "l-b", "app1", "dev-a", "expired", -2*time.Hour) // retired elsewhere already
	f.session(t, "l-c", "app1", "dev-a", "active", -time.Hour)
	f.session(t, "l-f", "app2", "dev-a", "active", -time.Minute) // lapsed, another app
	f.session(t, "l-live", "app1", "dev-a", "active", time.Hour)
	stamp := f.stamp()
	for _, sid := range []string{"l-a", "l-c"} {
		f.queue(t, sid+"-pend", sid, "tap", `{"ref":"e1"}`, "pending", stamp)
		f.queue(t, sid+"-deliv", sid, "screenshot", "{}", "delivered", stamp)
	}

	// Closing a lapsed session is not a 404: it succeeds, records the revocation, and takes whatever
	// the device never ran with it.
	w, err := do(t, f.sv.close, "POST", "/", req{actor: adminAll(), sid: "l-a"})
	if err != nil {
		t.Fatalf("close on a lapsed session: %v", err)
	}
	if w.Code != http.StatusOK || body(t, w)["closed"] != true {
		t.Fatalf("close response = %d %s", w.Code, w.Body)
	}
	if got := f.sessionStatus(t, "l-a"); got != "revoked" {
		t.Fatalf("status after closing a lapsed session = %q, want revoked", got)
	}
	for _, id := range []string{"l-a-pend", "l-a-deliv"} {
		if row, _ := f.command(t, id); row.Status.String != "expired" {
			t.Fatalf("%s survived the close of its session: %q", id, row.Status.String)
		}
	}
	// A second close is still the 404 a revoked session answers, and the session stays revoked.
	_, err = do(t, f.sv.close, "POST", "/", req{actor: adminAll(), sid: "l-a"})
	assertCode(t, err, httpx.CodeNotFound)
	if got := f.sessionStatus(t, "l-a"); got != "revoked" {
		t.Fatalf("a double close left status %q", got)
	}

	// A session already stored as 'expired' behaves the same way.
	if _, err = do(t, f.sv.close, "POST", "/", req{actor: adminAll(), sid: "l-b"}); err != nil {
		t.Fatalf("close on an 'expired' session: %v", err)
	}
	if got := f.sessionStatus(t, "l-b"); got != "revoked" {
		t.Fatalf("status = %q, want revoked", got)
	}

	// A read that has to reject the session writes the expiry down on its way out: the row stops
	// saying 'active' and its queue is retired, without the read succeeding.
	_, err = do(t, f.sv.command, "POST", "/", req{actor: adminAll(), sid: "l-c", body: `{"kind":"logs"}`})
	assertCode(t, err, httpx.CodeNotFound)
	if got := f.sessionStatus(t, "l-c"); got != "expired" {
		t.Fatalf("a rejected submission left the session %q, want expired", got)
	}
	for _, id := range []string{"l-c-pend", "l-c-deliv"} {
		if row, _ := f.command(t, id); row.Status.String != "expired" {
			t.Fatalf("%s survived its session's expiry: %q", id, row.Status.String)
		}
	}

	// A foreign app's lapsed session is retired by the attempt to use it too, and stays uncloseable
	// by that token.
	_, err = do(t, f.sv.command, "POST", "/", req{actor: adminApps("app1"), sid: "l-f", body: `{"kind":"logs"}`})
	assertCode(t, err, httpx.CodeNotFound)
	if got := f.sessionStatus(t, "l-f"); got != "expired" {
		t.Fatalf("l-f stored %q", got)
	}

	// list reads the same truth: no lapsed session reports 'active'.
	w, err = do(t, f.sv.list, "GET", "/", req{actor: adminAll()})
	if err != nil {
		t.Fatal(err)
	}
	statuses := map[string]string{}
	for _, it := range body(t, w)["items"].([]any) {
		m, _ := it.(map[string]any)
		statuses[stringOf(m["id"])] = stringOf(m["status"])
	}
	for _, id := range []string{"l-a", "l-b"} {
		if statuses[id] != "revoked" {
			t.Fatalf("%s read %q after close, want revoked", id, statuses[id])
		}
	}
	for _, id := range []string{"l-c", "l-f"} {
		if statuses[id] != "expired" {
			t.Fatalf("%s read %q, want expired", id, statuses[id])
		}
	}
	if statuses["l-live"] != "active" {
		t.Fatalf("a live session read %q", statuses["l-live"])
	}
	if n := f.count(t, `SELECT count(*) FROM debug_sessions WHERE status='active' AND expires_at<=`+"'"+f.stamp()+"'"); n != 0 {
		t.Fatalf("%d lapsed sessions are still stored as active", n)
	}

	// Authorization is unchanged: a scoped token still cannot close a foreign session, live or
	// lapsed, and a live foreign session still answers 403 rather than 404.
	_, err = do(t, f.sv.close, "POST", "/", req{actor: adminApps("app1"), sid: "l-f"})
	assertCode(t, err, httpx.CodeNotFound)
	if got := f.sessionStatus(t, "l-f"); got != "expired" {
		t.Fatalf("a foreign close changed the session to %q", got)
	}
	_, err = do(t, f.sv.close, "POST", "/", req{actor: adminApps("app2"), sid: "l-live"})
	assertCode(t, err, httpx.CodeForbidden)
	if got := f.sessionStatus(t, "l-live"); got != "active" {
		t.Fatalf("a refused close changed the session to %q", got)
	}
	if _, err = do(t, f.sv.close, "POST", "/", req{actor: adminApps("app2"), sid: "l-f"}); err != nil {
		t.Fatalf("a token scoped to app2 may close its own app's lapsed session: %v", err)
	}

	// Expiry never rewrites a session an operator closed: a revoked session whose window has also
	// passed keeps the queue state close left behind, through the read that refuses it and through
	// the inventory sweep alike.
	f.advance(2 * time.Hour)
	f.session(t, "l-kept", "app1", "dev-a", "revoked", -time.Minute)
	f.queue(t, "l-kept-q", "l-kept", "tap", `{"ref":"e9"}`, "pending", f.stamp())
	_, err = do(t, f.sv.command, "POST", "/", req{actor: adminAll(), sid: "l-kept", body: `{"kind":"logs"}`})
	assertCode(t, err, httpx.CodeNotFound)
	if _, err = do(t, f.sv.list, "GET", "/", req{actor: adminAll()}); err != nil {
		t.Fatal(err)
	}
	if row, _ := f.command(t, "l-kept-q"); row.Status.String != "pending" {
		t.Fatalf("expiry rewrote a revoked session's queued command to %q", row.Status.String)
	}
}

// TestListMarksLapsedSessionsExpired covers the same fix from the other side: the inventory is where
// a lapsed session becomes visibly expired, and the transition is persisted, not derived per read.
func TestListMarksLapsedSessionsExpired(t *testing.T) {
	f := newFixture(t)
	f.session(t, "i-live", "app1", "dev-a", "active", time.Hour)
	f.session(t, "i-gone", "app1", "dev-a", "active", -time.Second)
	f.queue(t, "i-gone-q", "i-gone", "logs", "{}", "pending", f.stamp())
	f.session(t, "i-other", "app2", "dev-a", "revoked", time.Hour)

	w, err := do(t, f.sv.list, "GET", "/", req{actor: adminApps("app1")})
	if err != nil {
		t.Fatal(err)
	}
	if s := statusesOf(t, w)["i-gone"]; s != "expired" {
		t.Fatalf("a scoped list read a lapsed session as %q", s)
	}
	if got := f.sessionStatus(t, "i-gone"); got != "expired" {
		t.Fatalf("the inventory read %q but stored %q", "expired", got)
	}
	if row, _ := f.command(t, "i-gone-q"); row.Status.String != "expired" {
		t.Fatalf("the inventory left a lapsed session's queue %q", row.Status.String)
	}
	if s := statusesOf(t, w)["i-live"]; s != "active" {
		t.Fatalf("a live session read %q", s)
	}
	if _, err = do(t, f.sv.list, "GET", "/?app=app2", req{actor: adminApps("app1")}); err == nil {
		t.Fatal("a scoped token listed another app's sessions")
	}
	// The revoked session the caller may not name is untouched by the sweep it triggered.
	if got := f.sessionStatus(t, "i-other"); got != "revoked" {
		t.Fatalf("status of the revoked foreign session = %q", got)
	}
}

func statusesOf(t *testing.T, w *httptest.ResponseRecorder) map[string]string {
	t.Helper()
	out := map[string]string{}
	items, _ := body(t, w)["items"].([]any)
	for _, it := range items {
		m, _ := it.(map[string]any)
		out[stringOf(m["id"])] = stringOf(m["status"])
	}
	return out
}
