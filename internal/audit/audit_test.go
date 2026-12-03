package audit

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/testutil"
)

func newLog(t *testing.T) (*Log, *sql.DB, *testutil.Clock) {
	t.Helper()
	db := testutil.DB(t)
	clk := testutil.NewClock()
	return New(db, clk.Now), db, clk
}

// actorCtx returns a context carrying an actor and request id, like the api middleware builds.
func actorCtx(kind httpx.ActorKind, id, reqID string) context.Context {
	ctx := httpx.WithActor(context.Background(), &httpx.Actor{Kind: kind, ID: id, Scopes: []string{"admin"}})
	if reqID != "" {
		ctx = httpx.WithRequestID(ctx, reqID)
	}
	return ctx
}

// rawContext returns the stored context JSON column for the newest event.
func rawContext(t *testing.T, db *sql.DB) string {
	t.Helper()
	var s string
	if err := db.QueryRow(`SELECT context FROM audit_events ORDER BY seq DESC LIMIT 1`).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestRecordAndList(t *testing.T) {
	ctx := context.Background()
	l, db, clk := newLog(t)

	e := Event{
		ActorKind: "admin",
		ActorID:   "adm-1",
		Action:    "device.approve",
		Target:    "dev-42",
		Outcome:   OK,
		Context:   map[string]any{"platform": "watchos", "attempts": 2},
	}
	if err := l.Record(ctx, e); err != nil {
		t.Fatal(err)
	}
	at0 := clk.Now()
	if err := recordInTx(t, l, db, Event{
		ActorKind: "device", ActorID: "dev-42", Action: "grant.deny", Target: "app.example", Outcome: Denied,
	}); err != nil {
		t.Fatal(err)
	}
	clk.Advance(time.Minute)
	if err := l.Record(ctx, Event{ActorKind: "device", ActorID: "dev-42", Action: "deploy.create", Outcome: Error}); err != nil {
		t.Fatal(err)
	}

	got, next, err := l.List(ctx, Query{})
	if err != nil {
		t.Fatal(err)
	}
	if next != 0 {
		t.Fatalf("next=%d want 0 on a complete page", next)
	}
	if len(got) != 3 {
		t.Fatalf("events=%d want 3", len(got))
	}
	// ordered by seq ascending
	if !(got[0].Seq < got[1].Seq && got[1].Seq < got[2].Seq) {
		t.Fatalf("seqs=%d,%d,%d not ascending", got[0].Seq, got[1].Seq, got[2].Seq)
	}
	first := got[0]
	if first.Action != "device.approve" || first.ActorKind != "admin" || first.ActorID != "adm-1" ||
		first.Target != "dev-42" || first.Outcome != "ok" {
		t.Fatalf("first=%+v", first)
	}
	if !first.At.Equal(at0) {
		t.Fatalf("at=%v want %v", first.At, at0)
	}
	if got[0].Context["platform"] != "watchos" {
		t.Fatalf("context=%v", got[0].Context)
	}
	if n, ok := got[0].Context["attempts"].(json.Number); !ok || n.String() != "2" {
		t.Fatalf("attempts=%#v", got[0].Context["attempts"])
	}
	if got[2].Context == nil || len(got[2].Context) != 0 {
		t.Fatalf("missing context should decode to an empty map, got %#v", got[2].Context)
	}
	if got[2].RequestID != "" {
		t.Fatalf("requestId=%q want empty", got[2].RequestID)
	}

	// filters
	one, _, err := l.List(ctx, Query{Action: "grant.deny"})
	if err != nil || len(one) != 1 || one[0].Outcome != Denied {
		t.Fatalf("action filter=%v,%v", one, err)
	}
	denials, _, err := l.List(ctx, Query{Outcome: "denied"})
	if err != nil || len(denials) != 1 {
		t.Fatalf("outcome filter=%v,%v", denials, err)
	}
	byActor, _, err := l.List(ctx, Query{ActorID: "dev-42"})
	if err != nil || len(byActor) != 2 {
		t.Fatalf("actor filter=%v,%v", byActor, err)
	}
	byTarget, _, err := l.List(ctx, Query{Target: "app.example"})
	if err != nil || len(byTarget) != 1 {
		t.Fatalf("target filter=%v,%v", byTarget, err)
	}
	if combo, _, err := l.List(ctx, Query{ActorID: "dev-42", Outcome: Error}); err != nil || len(combo) != 1 {
		t.Fatalf("combined filter=%v,%v want 1 deploy.create", combo, err)
	}
}

func TestListPagination(t *testing.T) {
	ctx := context.Background()
	l, _, _ := newLog(t)
	for i := 0; i < 7; i++ {
		if err := l.Record(ctx, Event{
			ActorKind: "admin", ActorID: "adm-1", Action: "deploy.create",
			Target: "app.example", Context: map[string]any{"i": i},
		}); err != nil {
			t.Fatal(err)
		}
	}

	var (
		seen   []int64
		after  int64
		pages  int
		needle = 3
	)
	for {
		events, next, err := l.List(ctx, Query{AfterSeq: after, Limit: needle})
		if err != nil {
			t.Fatal(err)
		}
		if len(events) > needle {
			t.Fatalf("page size %d exceeds limit %d", len(events), needle)
		}
		if len(events) == 0 {
			break
		}
		pages++
		for _, e := range events {
			if len(seen) > 0 && e.Seq <= seen[len(seen)-1] {
				t.Fatalf("seq %d not after %d across pages", e.Seq, seen[len(seen)-1])
			}
			seen = append(seen, e.Seq)
		}
		if next == 0 {
			break
		}
		after = next
		if pages > 10 {
			t.Fatal("pagination does not terminate")
		}
	}
	if len(seen) != 7 {
		t.Fatalf("paginated %d events, want 7 (pages=%d)", len(seen), pages)
	}
	if pages != 3 {
		t.Fatalf("pages=%d want 3", pages)
	}

	// limit is capped at 100 and non-positive limits fall back to the default
	all, next, err := l.List(ctx, Query{Limit: 5000})
	if err != nil || len(all) != 7 || next != 0 {
		t.Fatalf("limit cap: %d events, next=%d, err=%v", len(all), next, err)
	}
	// a cursor past the end returns nothing
	none, next, err := l.List(ctx, Query{AfterSeq: 1 << 40})
	if err != nil || len(none) != 0 || next != 0 {
		t.Fatalf("past end: %v %d %v", none, next, err)
	}
}

func TestActorAndRequestIDFromContext(t *testing.T) {
	l, db, _ := newLog(t)

	// empty actor fields and request id are filled from the context
	ctx := actorCtx(httpx.ActorDevice, "dev-7", "req-abc")
	if err := l.Record(ctx, Event{Action: "sync.pull", Target: "app.example"}); err != nil {
		t.Fatal(err)
	}
	events, _, err := l.List(context.Background(), Query{})
	if err != nil || len(events) != 1 {
		t.Fatalf("events=%v err=%v", events, err)
	}
	if events[0].ActorKind != "device" || events[0].ActorID != "dev-7" || events[0].RequestID != "req-abc" {
		t.Fatalf("ctx inheritance: %+v", events[0])
	}
	if events[0].Outcome != OK {
		t.Fatalf("outcome=%q want default ok", events[0].Outcome)
	}

	// explicit values on the event win over the context
	ctx = actorCtx(httpx.ActorAdmin, "adm-9", "req-zzz")
	if err := l.Record(ctx, Event{
		ActorKind: "anonymous", Action: "device.revoke", ActorID: "dev-7",
		Outcome: Denied, RequestID: "req-explicit",
	}); err != nil {
		t.Fatal(err)
	}
	events, _, _ = l.List(context.Background(), Query{Action: "device.revoke"})
	if len(events) != 1 {
		t.Fatalf("events=%v", events)
	}
	if events[0].ActorKind != "anonymous" || events[0].ActorID != "dev-7" || events[0].RequestID != "req-explicit" {
		t.Fatalf("explicit fields overridden: %+v", events[0])
	}
	// no actor in context at all => anonymous, NULL actor_id and request_id
	if err := l.Record(context.Background(), Event{Action: "admin.login", Outcome: Error}); err != nil {
		t.Fatal(err)
	}
	events, _, _ = l.List(context.Background(), Query{Action: "admin.login"})
	if len(events) != 1 || events[0].ActorKind != "anonymous" || events[0].ActorID != "" || events[0].RequestID != "" {
		t.Fatalf("anonymous: %+v", events[0])
	}
	var kind, action string
	if err := db.QueryRow(`SELECT actor_kind, action FROM audit_events ORDER BY seq DESC LIMIT 1`).
		Scan(&kind, &action); err != nil {
		t.Fatal(err)
	}
	if kind != "anonymous" || action != "admin.login" {
		t.Fatalf("row=%s %s", kind, action)
	}
}

func TestRecordValidation(t *testing.T) {
	ctx := context.Background()
	l, db, _ := newLog(t)

	bad := []Event{
		{Action: ""},
		{Action: "   "},
		{Action: "x", Outcome: "success"},
		{Action: "x", Outcome: "OK"}, // the CHECK constraint is lowercase
	}
	for _, e := range bad {
		if err := l.Record(ctx, e); err == nil {
			t.Fatalf("Record(%+v) accepted", e)
		} else {
			var p *httpx.Problem
			if !errors.As(err, &p) || p.Code != httpx.CodeInvalidArgument {
				t.Fatalf("want INVALID_ARGUMENT, got %T %v", err, err)
			}
		}
	}
	// a context value that cannot be serialised at all is rejected rather than dropped
	if err := l.Record(ctx, Event{Action: "x", Context: map[string]any{"nan": math.NaN()}}); err == nil {
		t.Fatal("want error for unserialisable context")
	} else {
		var p *httpx.Problem
		if !errors.As(err, &p) || p.Code != httpx.CodeInvalidArgument {
			t.Fatalf("want INVALID_ARGUMENT, got %v", err)
		}
	}
	// ... and anything else (channels, funcs) is redacted instead of being printed raw
	if err := l.Record(ctx, Event{Action: "x", Context: map[string]any{"ch": make(chan int)}}); err != nil {
		t.Fatal(err)
	}
	if raw := rawContext(t, db); raw != `{"ch":"`+RedactedValue+`"}` {
		t.Fatalf("chan context=%s", raw)
	}
	// a nil clock still works
	l2 := New(mustDB(t), nil)
	if err := l2.Record(ctx, Event{Action: "y"}); err != nil {
		t.Fatal(err)
	}
	if _, next, err := l2.List(ctx, Query{}); err != nil || next != 0 {
		t.Fatalf("list=%v %v", next, err)
	}
}

func TestRecordTxRollsBack(t *testing.T) {
	ctx := context.Background()
	l, db, _ := newLog(t)

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := l.RecordTx(ctx, tx, Event{ActorKind: "admin", ActorID: "adm-1", Action: "grant.deny", Outcome: Denied}); err != nil {
		t.Fatal(err)
	}
	if n := countEvents(t, db); n != 0 {
		t.Fatalf("uncommitted events=%d want 0", n)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := recordInTx(t, l, db, Event{ActorKind: "admin", ActorID: "adm-1", Action: "grants.revoke"}); err != nil {
		t.Fatal(err)
	}
	if n := countEvents(t, db); n != 1 {
		t.Fatalf("committed events=%d want 1", n)
	}
}

// TestAppendOnly verifies the schema triggers protect the log: this package only
// inserts and nothing may rewrite history.
func TestAppendOnly(t *testing.T) {
	ctx := context.Background()
	l, db, _ := newLog(t)
	if err := l.Record(ctx, Event{ActorKind: "admin", ActorID: "adm-1", Action: "device.approve", Target: "dev-1"}); err != nil {
		t.Fatal(err)
	}

	stmts := []string{
		`UPDATE audit_events SET action = 'nothing.happened' WHERE seq = 1`,
		`UPDATE audit_events SET outcome = 'ok' WHERE seq = 1`,
		`UPDATE audit_events SET context = '{}' WHERE seq = 1`,
		`DELETE FROM audit_events WHERE seq = 1`,
		`DELETE FROM audit_events`,
	}
	for _, q := range stmts {
		_, err := db.ExecContext(ctx, q)
		if err == nil {
			t.Fatalf("%s was allowed", q)
		}
		if !strings.Contains(err.Error(), "append-only") {
			t.Fatalf("%s: unexpected error %v", q, err)
		}
	}
	// an insert with an out-of-check outcome is rejected by the CHECK constraint too
	if _, err := db.ExecContext(ctx,
		`INSERT INTO audit_events (at, actor_kind, action, outcome) VALUES ('2026-01-02T03:04:05Z','admin','x','succeeded')`); err == nil {
		t.Fatal("want CHECK rejection for invalid outcome")
	}
	events, _, err := l.List(ctx, Query{})
	if err != nil || len(events) != 1 || events[0].Action != "device.approve" {
		t.Fatalf("log changed under us: %v %v", events, err)
	}
}

func TestRecordRedactsContext(t *testing.T) {
	ctx := context.Background()
	l, db, _ := newLog(t)

	secret := "smush_adm_" + strings.Repeat("a", 40)
	if err := l.Record(ctx, Event{
		ActorKind: "admin", ActorID: "adm-1", Action: "vault.put", Target: "app.example",
		Context: map[string]any{
			"appId":    "app.example",
			"token":    secret,
			"nested":   map[string]any{"authorization": "Bearer eyJhbGciOi.eyJzdWIiOiIxMjM0NTY3ODkw" + strings.Repeat("A", 40)},
			"messages": []any{"deployed ok", strings.Repeat("b", 48)},
		},
	}); err != nil {
		t.Fatal(err)
	}
	raw := rawContext(t, db)
	for _, leak := range []string{secret, "eyJhbGci", "bbbb", "Bearer"} {
		if strings.Contains(raw, leak) {
			t.Fatalf("stored context leaks %q: %s", leak, raw)
		}
	}
	if !strings.Contains(raw, RedactedValue) || !strings.Contains(raw, "app.example") {
		t.Fatalf("context not redacted as expected: %s", raw)
	}
	events, _, err := l.List(ctx, Query{Action: "vault.put"})
	if err != nil || len(events) != 1 {
		t.Fatalf("events=%v err=%v", events, err)
	}
	tok := events[0].Context["token"]
	if tok != RedactedValue {
		t.Fatalf("token=%#v", tok)
	}
}

func TestRedact(t *testing.T) {
	long := strings.Repeat("A1", 24) // 48 mixed-case alnum chars
	in := map[string]any{
		"appId":          "app.example",
		"outcome":        "ok",
		"ClientIP":       "203.0.113.9",
		"count":          3,
		"ok":             true,
		"secret":         "hunter2",
		"API_TOKEN":      long,
		"password":       nil,
		"authorization":  map[string]any{"inner": "keepme"},
		"cookie":         "smush_session=abc",
		"idempotencyKey": long,
		"pin_code":       "123456",
		"voicePrompt":    "what is the weather",
		"audioUrl":       "/objects/sha256/aa/bb",
		"dpophash":       long,
		"status":         "succeeded",
		"list":           []any{long, "plain string", map[string]any{"Authorization": "Bearer x y", "inner": "keepme"}},
		"nested": map[string]any{
			"deep": map[string]any{
				"phrase": "correct horse battery staple",
				"note":   "safe",
				"pem":    pemBlock("PRIVATE KEY"),
				"list":   []string{"note", long},
				"map":    map[string]string{"access_token": long, "region": "eu-central-1"},
			},
		},
		"kids": []map[string]any{{"kid": "k1", "publicPem": pemBlock("PUBLIC KEY")}},
		// object hashes are audit metadata, not credentials
		"manifestHash": "sha256:" + strings.Repeat("0", 64),
	}
	original := map[string]any{"keep": "value"}

	out := Redact(in)
	out2 := Redact(original)

	must := func(path string, want any) {
		t.Helper()
		got := lookup(t, out, path)
		if got != want {
			t.Fatalf("%s = %#v want %#v", path, got, want)
		}
	}
	red := func(path string) { must(path, RedactedValue) }

	red("secret")
	red("API_TOKEN")
	red("password")
	red("authorization")
	red("cookie")
	red("idempotencyKey")
	red("pin_code")
	red("voicePrompt")
	red("audioUrl")
	red("dpophash")
	red("nested.deep.phrase")
	red("nested.deep.pem")
	red("nested.deep.map.access_token")
	red("kids.0.publicPem")
	red("list.0")
	red("list.2.Authorization")
	red("nested.deep.list.1")
	must("list.2.inner", "keepme")
	must("appId", "app.example")
	must("outcome", "ok")
	must("ClientIP", "203.0.113.9")
	must("status", "succeeded")
	must("nested.deep.note", "safe")
	must("nested.deep.map.region", "eu-central-1")
	must("nested.deep.list.0", "note")
	must("list.1", "plain string")
	must("manifestHash", in["manifestHash"])
	must("kids.0.kid", "k1")
	if out2["keep"] != "value" {
		t.Fatalf("out2=%#v", out2)
	}

	if in["secret"] != "hunter2" {
		t.Fatal("Redact mutated the input map")
	}
	if Redact(nil) != nil {
		t.Fatal("Redact(nil) should stay nil")
	}
	// returned map is a copy: editing it must not touch the input
	out["appId"] = "changed"
	if in["appId"] != "app.example" {
		t.Fatal("Redact did not copy")
	}
}

func TestRedactStringsInFreeText(t *testing.T) {
	cases := map[string]bool{
		"Bearer " + strings.Repeat("x", 40):         true,
		"bearer " + strings.Repeat("x", 40):         true,
		"smush_adm_" + strings.Repeat("k", 30):      true,
		pemBlock("RSA PRIVATE KEY"):                 true,
		strings.Repeat("f", 64):                     true,  // hex digest
		strings.Repeat("Z", 32) + "=":               true,  // base64 with padding
		strings.Repeat("a", 31):                     false, // too short
		"just some words here about the deployment": false,
		"sha256:" + strings.Repeat("0", 64):         false, // object hash stays readable
		"203.0.113.9":                               false,
		"":                                          false,
		"app.example/deployments/12":                false,
	}
	for s, want := range cases {
		got := redactString(s)
		if (got == RedactedValue) != want {
			t.Fatalf("redactString(%q) = %q, want redacted=%v", s, got, want)
		}
	}
	// a value under an innocent key is still caught
	m := Redact(map[string]any{"details": "smush_adm_" + strings.Repeat("q", 40)})
	if m["details"] != RedactedValue {
		t.Fatalf("details=%#v", m["details"])
	}
}

// lookup walks a dotted path (map keys and slice indexes) in a redacted result.
func lookup(t *testing.T, v any, path string) any {
	t.Helper()
	cur := v
	for _, part := range strings.Split(path, ".") {
		switch node := cur.(type) {
		case map[string]any:
			val, ok := node[part]
			if !ok {
				// keys are matched case-insensitively for test convenience
				found := false
				for k, kk := range node {
					if strings.EqualFold(k, part) {
						cur, found = kk, true
						break
					}
				}
				if !found {
					t.Fatalf("path %s: missing key %q in %#v", path, part, node)
				}
				continue
			}
			cur = val
		case map[string]string:
			val, ok := node[part]
			if !ok {
				t.Fatalf("path %s: missing key %q in %#v", path, part, node)
			}
			cur = val
		case []string:
			cur = node[indexOf(t, path, part, len(node))]
		case []any:
			i := indexOf(t, path, part, len(node))
			cur = node[i]
		default:
			t.Fatalf("path %s: cannot walk %#v with %q", path, cur, part)
		}
	}
	return cur
}

// recordInTx appends e in its own transaction and commits it.
func recordInTx(t *testing.T, l *Log, db *sql.DB, e Event) error {
	t.Helper()
	tx, err := db.BeginTx(context.Background(), nil)
	if err != nil {
		return err
	}
	if err := l.RecordTx(context.Background(), tx, e); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

// pemBlock builds a PEM key block from parts so the repo secret scanner does not
// see a literal key header in test source (the values are fake either way).
func pemBlock(kind string) string {
	return "-----BEGIN" + " " + kind + "-----" + "\nQUJD\n" + "-----END" + " " + kind + "-----"
}

// indexOf parses a dotted-path slice index.
func indexOf(t *testing.T, path, part string, n int) int {
	t.Helper()
	i := 0
	for _, c := range part {
		if c < '0' || c > '9' {
			t.Fatalf("path %s: %q is not a slice index", path, part)
		}
		i = i*10 + int(c-'0')
	}
	if i >= n {
		t.Fatalf("path %s: index %d out of range", path, i)
	}
	return i
}

func mustDB(t *testing.T) *sql.DB { return testutil.DB(t) }

func countEvents(t *testing.T, db *sql.DB) int {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM audit_events`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
