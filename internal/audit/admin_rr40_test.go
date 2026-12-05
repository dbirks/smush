package audit

// Tests for the rereview-40 fixes in this package: RR40-003 (a cancelled request context must
// not drop the journal write), RR40-005 (Target passes the value-redaction rules), RR40-006 (a
// password hash in PHC form is not stored, under any key) and RR40-010 (AdminActor names the
// administrator a change authenticated, overriding the anonymous ctx actor). All fixtures are
// synthetic; the hash-shaped strings are assembled at run time so no source line holds a whole
// credential-shaped literal.

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/httpx"
)

// phcProbe rebuilds the value rereview-40 §2 proved was written verbatim: an argon2id PHC string
// inside prose, under a key (`label`) that is not secret-named.
func phcProbe(t *testing.T) string {
	t.Helper()
	return "phc in label: " + phc("argon2id", "m=65536,t=3,p=4")
}

// phc assembles one fake Password Hashing Competition string from its parts: the source of this
// file never holds the whole literal (push-time secret scan), and the material is generated from a
// fixed pattern rather than copied from anywhere.
func phc(algo, params string) string {
	b64 := func(n int) string {
		const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"
		var b strings.Builder
		for i := 0; i < n; i++ {
			b.WriteByte(alphabet[(i*7)%len(alphabet)])
		}
		return b.String()
	}
	return "$" + algo + "$v=19$" + params + "$" + b64(22) + "$" + b64(43)
}

// phcVariants returns one fake hash per PHC framing the redactor is expected to catch.
func phcVariants(t *testing.T) []string {
	t.Helper()
	body := strings.Repeat("a", 12)
	return []string{
		"$" + "argon2id" + "$v=19$m=65536,t=3,p=2$" + body + "$" + body,
		"$" + "argon2i" + "$v=19$m=4096,t=3,p=1$" + body + "$" + body,
		"$" + "argon2d" + "$v=19$m=4096,t=3,p=1$" + body + "$" + body,
		"$" + "scrypt" + "$N=16,r=8,p=1$" + body + "$" + body,
		"$" + "2a$" + "10$" + body + body,
		"$" + "2b$" + "10$" + body + body,
		"$" + "2y$" + "10$" + body + body,
	}
}

// TestAuditAdminSurvivesCancelledContext is RR40-003: a client disconnect between the change and its
// journal write must not lose the event. The context values (actor, request id) still come from
// the cancelled ctx; only cancellation is detached.
func TestAuditAdminSurvivesCancelledContext(t *testing.T) {
	_, db, clk := newLog(t)
	ctx, cancel := context.WithCancel(context.Background())
	ctx = httpx.WithActor(ctx, &httpx.Actor{Kind: httpx.ActorAdmin, ID: "adm-cancel"})
	ctx = httpx.WithRequestID(ctx, "req-cancel-1")
	cancel()

	if err := Admin(ctx, db, clk.Now, "app.archive", "app-cancel", OK, map[string]any{"appId": "app.example"}); err != nil {
		t.Fatalf("Admin with a cancelled ctx: %v", err)
	}
	var kind, actorID, target, requestID string
	if err := db.QueryRow(`SELECT actor_kind, actor_id, target, request_id FROM audit_events
		ORDER BY seq DESC LIMIT 1`).Scan(&kind, &actorID, &target, &requestID); err != nil {
		t.Fatal(err)
	}
	if kind != string(httpx.ActorAdmin) || actorID != "adm-cancel" || target != "app-cancel" || requestID != "req-cancel-1" {
		t.Fatalf("cancelled ctx row lost actor or request values: %s %s %s %s", kind, actorID, target, requestID)
	}

	// The same holds for an expired deadline, which is the other thing a disconnect produces.
	dead, deadCancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Hour))
	defer deadCancel()
	if err := Admin(dead, db, clk.Now, "app.archive", "app-deadline", OK, nil); err != nil {
		t.Fatalf("Admin with an expired ctx: %v", err)
	}
	if err := db.QueryRow(`SELECT target FROM audit_events ORDER BY seq DESC LIMIT 1`).Scan(&target); err != nil {
		t.Fatal(err)
	}
	if target != "app-deadline" {
		t.Fatalf("latest target = %q, want the expired-deadline row to have landed", target)
	}
}

// TestAuditAdminActorOverridesContextActor is RR40-010: an explicit server-derived actor wins over the
// anonymous one the middleware attached, and an empty one still falls back to ctx.
func TestAuditAdminActorOverridesContextActor(t *testing.T) {
	_, db, clk := newLog(t)
	anon := context.Background()
	if err := AdminActor(anon, db, clk.Now, string(httpx.ActorAdmin), "adm-login", "admin.login", "admin", OK, nil); err != nil {
		t.Fatal(err)
	}
	var kind, actorID sql.NullString
	if err := db.QueryRow(`SELECT actor_kind, actor_id FROM audit_events ORDER BY seq DESC LIMIT 1`).
		Scan(&kind, &actorID); err != nil {
		t.Fatal(err)
	}
	if kind.String != string(httpx.ActorAdmin) || actorID.String != "adm-login" {
		t.Fatalf("explicit actor not stored: %+v %+v", kind, actorID)
	}

	ctx := actorCtx(httpx.ActorAdmin, "adm-token", "req-actor-2")
	if err := AdminActor(ctx, db, clk.Now, "", "", "token.revoke", "tok-2", OK, nil); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT actor_kind, actor_id FROM audit_events ORDER BY seq DESC LIMIT 1`).
		Scan(&kind, &actorID); err != nil {
		t.Fatal(err)
	}
	if kind.String != string(httpx.ActorAdmin) || actorID.String != "adm-token" {
		t.Fatalf("empty override did not fall back to ctx: %+v %+v", kind, actorID)
	}
}

// TestAuditTargetRedactedByValueRules is RR40-005: the target column is judged by the credential value
// rules, while ordinary server-minted targets survive.
func TestAuditTargetRedactedByValueRules(t *testing.T) {
	l, db, _ := newLog(t)
	const bearer = "Bearer" + " " + "dGVzdC10b2tlbi12YWx1ZS1ub3QtYS1zZWNyZXQ"
	cases := []struct {
		target string
		want   string
	}{
		{"app.example", "app.example"}, // names and ids survive
		{"audit.probe", "audit.probe"}, // secret names survive
		{"00000000-0000-7000-8000-000000000000", "00000000-0000-7000-8000-000000000000"}, // canonical uuid
		{bearer, RedactedValue},                   // a bearer credential does not
		{phcProbe(t), RedactedValue},              // nor does a password hash
		{strings.Repeat("A1", 24), RedactedValue}, // nor a long mixed-case blob
	}
	for i, tc := range cases {
		action := "gate.check.target"
		if err := l.Record(context.Background(), Event{ActorKind: "admin", ActorID: "adm-t",
			Action: action, Target: tc.target, Outcome: OK}); err != nil {
			t.Fatalf("case %d: Record: %v", i, err)
		}
		var got sql.NullString
		if err := db.QueryRow(`SELECT target FROM audit_events WHERE action = ? ORDER BY seq DESC LIMIT 1`,
			action).Scan(&got); err != nil {
			t.Fatalf("case %d: %v", i, err)
		}
		if got.String != tc.want {
			t.Errorf("case %d: stored target = %q, want %q", i, got.String, tc.want)
		}
	}
}

// TestAuditRedactsPasswordHashValues is RR40-006: the backstop catches a PHC-formatted hash under a
// benign key (the probe rereview-40 wrote verbatim) and every key name that means "credential".
func TestAuditRedactsPasswordHashValues(t *testing.T) {
	for _, v := range phcVariants(t) {
		if got := redactString(v); got != RedactedValue {
			t.Errorf("redactString(%q…) = %q, want %q", v[:min(24, len(v))], got, RedactedValue)
		}
		if got := redactString("phc in label: " + v); got != RedactedValue {
			t.Errorf("a hash inside prose was kept: %q", got)
		}
		if got := Redact(map[string]any{"label": v})["label"]; got != RedactedValue {
			t.Errorf("Redact(label) = %#v, want %q", got, RedactedValue)
		}
	}
	if got := redactString(phcProbe(t)); got != RedactedValue {
		t.Errorf("the rereview-40 probe value was stored verbatim: %q", got)
	}

	// Key names that mean "the credential itself" blank whatever they hold.
	for _, key := range []string{"hash", "Hash", "HASH", "hashes", "phc", "PHC", "phc_hash",
		"verifier", "verifierValue", "credential"} {
		if !isSecretKey(key) {
			t.Errorf("isSecretKey(%q) = false, want the value redacted", key)
		}
		if got := Redact(map[string]any{key: "hunter2-fake"})[key]; got != RedactedValue {
			t.Errorf("Redact(%q=…) = %#v, want %q", key, got, RedactedValue)
		}
	}

	// The documented exceptions stay readable: a qualified object digest is content metadata, and
	// `credentials` (plural) is a container the redactor walks field by field, not a value to drop.
	for _, key := range []string{"manifestHash", "objectHash", "plainHash", "oldObjectHash",
		"credentials", "credentialStore"} {
		if isSecretKey(key) {
			t.Errorf("isSecretKey(%q) = true, want the qualified name treated as metadata", key)
		}
	}

	// Prose that merely names an algorithm is not a credential: the value rule needs the PHC
	// framing, so rows that say which algorithm rotated stay readable.
	for _, s := range []string{"argon2id", "bcrypt", "scrypt params rotated",
		"sha256:" + strings.Repeat("0", 64)} {
		if got := redactString(s); got != s {
			t.Errorf("redactString(%q) = %q, want it untouched", s, got)
		}
	}

	// And through Record, i.e. the column, not just the function.
	l, db, _ := newLog(t)
	if err := l.Record(context.Background(), Event{ActorKind: "admin", ActorID: "adm-phc",
		Action: "admin.password.probe", Target: "admin", Context: map[string]any{"label": phcProbe(t)}}); err != nil {
		t.Fatal(err)
	}
	var raw string
	if err := db.QueryRow(`SELECT context FROM audit_events ORDER BY seq DESC LIMIT 1`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(raw, "argon2id") || strings.Contains(raw, "m=65536") {
		t.Fatalf("stored context carries the password hash: %s", raw)
	}
	if !strings.Contains(raw, RedactedValue) {
		t.Fatalf("stored context is not redacted: %s", raw)
	}
}
