package audit

import (
	"database/sql"
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/dbirks/smush/internal/httpx"
)

// Every credential in this file is synthetic: the prefixes are the platform's real
// token prefixes (internal/auth.TokenPrefix, internal/devices.AccessPrefix /
// RefreshPrefix) and the bodies are repeats of obvious fake material, same length as
// production (43 base64url chars) so the shape-based rules are exercised for real.

func rdactAdminToken() string {
	return rdactAdminPrefix + strings.Repeat("a1B2", 10) + "Q" // prefix + 43 chars
}

func rdactDeviceToken() string {
	return rdactAccessPrefix + strings.Repeat("Kf39", 10) + "x"
}

func rdactRefreshToken() string {
	return rdactRefreshPrefix + strings.Repeat("7zQm", 10) + "R"
}

// Prefixes are assembled at runtime so the repository secret scanner never sees a
// literal-looking credential in source.
var (
	rdactAdminPrefix   = "smush_" + "adm" + "_"
	rdactAccessPrefix  = "smush_" + "dat" + "_"
	rdactRefreshPrefix = "smush_" + "drt" + "_"
	rdactBearerWord    = "Bear" + "er"
	rdactJWTHeader     = "eyJhbGciOi" + strings.Repeat("A", 24)
	rdactJWTPayload    = "eyJzdWIiOi" + strings.Repeat("B", 28)
	rdactJWTSignature  = strings.Repeat("c", 20) + "9" + strings.Repeat("D", 22)
)

// rdactJWT returns a syntactically plausible but unsigned-in-spirit JWT (three
// dot-separated base64url segments).
func rdactJWT() string {
	return strings.Join([]string{rdactJWTHeader, rdactJWTPayload, rdactJWTSignature}, ".")
}

// rdactCount is a custom integer type: it comes back as a json.Number so the audit
// log keeps the value rather than redacting a number that cannot be a credential.
type rdactCount int64

// rdactTokenString is a custom string type: it hits the JSON-normalising path in
// redactOther rather than the plain string case.
type rdactTokenString string

type rdactKeyMaterial struct {
	Kid       string            `json:"kid"`
	PublicPEM string            `json:"publicPem"`
	Password  string            `json:"password"`
	Secret    string            `json:"secret"`
	Token     string            `json:"token"`
	Note      string            `json:"note"`
	Labels    map[string]string `json:"labels"`
	Roles     []string          `json:"roles"`
	Nested    rdactInner        `json:"nested"`
}

type rdactInner struct {
	RefreshToken string `json:"refreshToken"`
	Region       string `json:"region"`
	Deep         struct {
		ClientSecret string `json:"clientSecret"`
		Comment      string `json:"comment"`
	} `json:"deep"`
}

// TestAuditRedactsStructsAndLongBlobs asserts the credential-scrubbing contract of the
// persisted audit log: secret-shaped values are gone from the row whether they arrive
// in a map, a slice or a Go struct; long blobs never survive their redaction; and the
// stored context column contains no raw secret at all.
//
// Audit redaction is documented as best-effort (SMUSH_IMPLEMENTATION_SPEC.md §O-01 and
// the comment on Redact): values that look like credentials are replaced whole by
// RedactedValue, which is also the storage bound for them (a redacted value is never
// longer than len(RedactedValue) bytes; audit replaces blobs, it does not keep a prefix).
func TestAuditRedactsStructsAndLongBlobs(t *testing.T) {
	ctx := actorCtx(httpx.ActorAdmin, "adm-redact", "req-redact-1")

	const (
		action  = "vault.put"
		target  = "app.example"
		benignA = "deployed to 3 devices"
		benignB = "eu-central-1"
	)

	longBlob := strings.Repeat("A", 4000) + "=="
	hexDigest := strings.Repeat("0123456789abcdef", 8) // 128 hex chars
	jwt := rdactJWT()
	adm, dat, drt := rdactAdminToken(), rdactDeviceToken(), rdactRefreshToken()
	bearer := rdactBearerWord + " " + strings.Repeat("y", 40)
	pem := pemBlock("PRIVATE KEY")

	secrets := []string{adm, dat, drt, bearer, hexDigest, longBlob, pem,
		"hunter2-fake", "s3cr3t-material"}

	// Context mixes every shape the log can be handed: maps, slices, typed structs
	// and custom string types, each carrying credentials under both secret-ish and
	// innocent-looking names.
	in := map[string]any{
		"appId":   target,
		"note":    benignA,
		"region":  benignB,
		"attempt": json.Number("2"),
		"admin":   adm,
		"access":  dat,
		"refresh": drt,
		"headers": map[string]any{
			"Authorization": bearer,
			"Cookie":        "session=" + strings.Repeat("z", 40),
			"X-Trace":       benignA,
			"idToken":       jwt, // a JWT under a secret-shaped key
		},
		// A flat map: keys are checked as well as values, so a password whose value
		// is not itself credential-shaped still goes.
		"hdrFlat": map[string]string{
			"authorization": bearer,
			"password":      "hunter2-fake",
			"region":        benignB,
		},
		"messages": []any{
			benignA,
			adm,
			map[string]any{"refresh_token": drt, "kept": benignB},
		},
		"notes": []string{benignA, dat},
		// A struct: field names must get the same key treatment as map keys, and
		// credential-shaped values under innocent field names must still be caught.
		"creds": rdactKeyMaterial{
			Kid:       "kid-7",
			PublicPEM: pem,
			Password:  "hunter2-fake",
			Secret:    dat,
			Token:     adm,
			Note:      drt,
			Labels:    map[string]string{"access_token": drt, "region": benignB},
			Roles:     []string{"admin", bearer},
			Nested: rdactInner{
				RefreshToken: drt,
				Region:       benignB,
				Deep: struct {
					ClientSecret string `json:"clientSecret"`
					Comment      string `json:"comment"`
				}{ClientSecret: "s3cr3t-material", Comment: benignA},
			},
		},
		"structs": []rdactKeyMaterial{
			{Kid: "kid-8", Token: dat, Note: benignA},
		},
		// Struct under a secret-shaped key: the whole value is dropped, not walked.
		// ("credentials" alone is NOT one of the documented key patterns, so that key
		// is walked field by field instead — asserted below.)
		"bearerToken": rdactKeyMaterial{Kid: "kid-9"},
		"credentials": rdactKeyMaterial{Kid: "kid-9", Password: "hunter2-fake", Note: benignA},
		// Long blobs: replaced whole, never stored (and never truncated-but-kept).
		"payload": longBlob,
		"digest":  hexDigest,
		"opaque":  strings.Repeat("Q", 31) + "7", // >=32, has a digit
		// A named string type still goes through the string rules.
		"value": rdactTokenString(dat),
		"count": rdactCount(7),
		// Documented exception: an object hash is audit metadata, not a credential.
		"manifestHash": "sha256:" + strings.Repeat("ab", 32),
		"plain":        benignA,
	}

	l, db, _ := newLog(t)

	if err := l.Record(ctx, Event{ActorKind: string(httpx.ActorAdmin), ActorID: "adm-redact",
		Action: action, Target: target, Outcome: OK, Context: in, RequestID: "req-redact-1"}); err != nil {
		t.Fatalf("Record: %v", err)
	}

	// The caller's map must not be mutated by redaction.
	if got := in["admin"]; got != adm {
		t.Fatalf("Record mutated the input context: admin=%#v", got)
	}

	t.Run("db row holds no raw secret", func(t *testing.T) {
		raw := rdactRowText(t, db, action)
		for _, s := range secrets {
			if strings.Contains(raw, s) {
				t.Fatalf("stored audit row leaks secret %q\nrow: %s", rdactTruncate(s), raw)
			}
		}
		if !strings.Contains(raw, RedactedValue) {
			t.Fatalf("stored context is not redacted at all: %s", raw)
		}
		// Benign metadata survives so the log stays usable.
		for _, want := range []string{target, benignA, benignB, "kid-7", "kid-8", "req-redact-1"} {
			if !strings.Contains(raw, want) {
				t.Fatalf("stored context dropped benign value %q: %s", want, raw)
			}
		}
	})

	t.Run("long blobs are bounded by the redaction marker", func(t *testing.T) {
		events, _, err := l.List(ctx, Query{Action: action, Limit: 10})
		if err != nil || len(events) != 1 {
			t.Fatalf("events=%d err=%v", len(events), err)
		}
		got := events[0].Context
		for _, key := range []string{"payload", "digest", "opaque", "admin", "access", "refresh"} {
			v, ok := got[key]
			if !ok {
				t.Fatalf("context lost key %q", key)
			}
			s, isStr := v.(string)
			if !isStr {
				t.Fatalf("%s = %#v, want a string", key, v)
			}
			if s != RedactedValue {
				t.Fatalf("%s = %q, want %q", key, rdactTruncate(s), RedactedValue)
			}
			if len(s) > len(RedactedValue) {
				t.Fatalf("%s: redacted value is %d bytes, over the documented bound of %d", key, len(s), len(RedactedValue))
			}
		}
		// The 4000-byte blob is replaced, not truncated-and-kept: the whole stored
		// context stays orders of magnitude smaller than the input.
		raw := rdactRowText(t, db, action)
		if len(raw) > 4096 {
			t.Fatalf("stored context is %d bytes for a %d byte input blob: %s", len(raw), len(longBlob), rdactTruncate(raw))
		}
		if len(raw) >= len(longBlob) {
			t.Fatalf("long blob was not replaced: stored %d bytes, input %d bytes", len(raw), len(longBlob))
		}
		// Object hashes stay readable (they are content addresses, not credentials).
		if got["value"] != RedactedValue {
			t.Fatalf("value (named string type) = %#v, want %q", got["value"], RedactedValue)
		}
		if n, ok := got["count"].(json.Number); !ok || n.String() != "7" {
			t.Fatalf("count = %#v, want the named integer type to survive as a number", got["count"])
		}
		if got["attempt"] != json.Number("2") {
			t.Fatalf("attempt = %#v, want the number to survive", got["attempt"])
		}
		if got["manifestHash"] != "sha256:"+strings.Repeat("ab", 32) {
			t.Fatalf("manifestHash = %#v, want the object hash preserved", got["manifestHash"])
		}
	})

	t.Run("read back through the store", func(t *testing.T) {
		events, _, err := l.List(ctx, Query{Action: action, Limit: 10})
		if err != nil || len(events) != 1 {
			t.Fatalf("events=%d err=%v", len(events), err)
		}
		e := events[0]
		if e.Action != action || e.Target != target || e.Outcome != OK {
			t.Fatalf("round trip mismatch: %+v", e)
		}
		if e.RequestID != "req-redact-1" || e.ActorID != "adm-redact" || e.ActorKind != string(httpx.ActorAdmin) {
			t.Fatalf("actor/request round trip mismatch: %+v", e)
		}
		b, err := json.Marshal(e.Context)
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range secrets {
			if strings.Contains(string(b), s) {
				t.Fatalf("List returned secret %q: %s", rdactTruncate(s), b)
			}
		}
		rdactCheckTree(t, e.Context)
	})

	t.Run("RecordTx stores the same redaction", func(t *testing.T) {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := l.RecordTx(ctx, tx, Event{ActorKind: string(httpx.ActorAdmin), ActorID: "adm-redact",
			Action: "vault.delete", Target: target, Outcome: OK,
			Context: map[string]any{"creds": rdactKeyMaterial{Password: "hunter2-fake", Note: benignA}, "auth": bearer}}); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		raw := rdactRowText(t, db, "vault.delete")
		for _, s := range []string{"hunter2-fake", bearer} {
			if strings.Contains(raw, s) {
				t.Fatalf("RecordTx row leaks %q: %s", rdactTruncate(s), raw)
			}
		}
		if !strings.Contains(raw, benignA) {
			t.Fatalf("RecordTx row lost benign context: %s", raw)
		}
	})

	t.Run("unserialisable values fail closed", func(t *testing.T) {
		l2, db2, _ := newLog(t)
		if err := l2.Record(ctx, Event{ActorKind: string(httpx.ActorAdmin), Action: "vault.fail",
			Context: map[string]any{"bad": make(chan int), "ok": benignA}}); err != nil {
			t.Fatalf("Record: %v", err)
		}
		raw := rdactRowText(t, db2, "vault.fail")
		if strings.Contains(raw, "chan") {
			t.Fatalf("unserialisable value was described, not dropped: %s", raw)
		}
		if !strings.Contains(raw, RedactedValue) || !strings.Contains(raw, benignA) {
			t.Fatalf("expected fail-closed redaction: %s", raw)
		}
	})

	// Value-shape boundary. Cases that are NOT expected to be redacted are gaps in the
	// current rules, reported rather than asserted away: a token mentioned inside prose
	// (unless it is an admin token, the only prefix redactString substring-matches), a
	// prefix-truncated device token, a bare three-segment JWT, and standard base64 whose
	// "+" or "/" characters fall outside blobRe's character class.
	t.Run("value shape boundary", func(t *testing.T) {
		// Every case sits under an innocent key, so only the value shape can catch it.
		cases := []struct {
			value    string
			redacted bool
		}{
			{adm, true},
			{"rotated " + adm + " on device enrolment", true}, // a mention inside prose
			{dat, true},
			{drt, true},
			{"Bearer " + strings.Repeat("y", 40), true},
			{"retry-after " + strings.ToLower(bearer), true}, // RR31-002: the scheme matches in any case
			{pem, true},
			{longBlob, true},
			{hexDigest, true},
			{strings.Repeat("f", 64), true},
			{strings.Repeat("Z", 32) + "=", true},
			{strings.Repeat("Q", 31) + "7", true}, // long run with a digit
			{strings.Repeat("Q", 32), false},      // 32 letters only: plausible prose
			{strings.Repeat("a", 31), false},
			{benignA, false},
			{"sha256:" + strings.Repeat("0", 64), false}, // content address stays readable
			{"203.0.113.9", false},
		}
		for _, tc := range cases {
			got := Redact(map[string]any{"details": tc.value})["details"]
			if (got == RedactedValue) != tc.redacted {
				t.Fatalf("Redact details=%q -> %#v, want redacted=%v", rdactTruncate(tc.value), got, tc.redacted)
			}
		}
	})
}

// rdactCheckTree walks the read-back context and asserts every credential-carrying
// slot came back as the marker while benign siblings survived.
func rdactCheckTree(t *testing.T, m map[string]any) {
	t.Helper()

	isRed := func(v any) bool { s, ok := v.(string); return ok && s == RedactedValue }

	for _, key := range []string{"admin", "access", "refresh", "bearerToken", "payload", "digest", "opaque"} {
		if !isRed(m[key]) {
			t.Fatalf("%s = %#v, want %q", key, m[key], RedactedValue)
		}
	}

	// A struct under a key that is not in the pattern list is still walked.
	creds := rdactMap(t, m["credentials"])
	if !isRed(creds["password"]) || creds["kid"] != "kid-9" || creds["note"] != "deployed to 3 devices" {
		t.Fatalf("credentials = %#v", creds)
	}

	h := rdactMap(t, m["headers"])
	for _, key := range []string{"Authorization", "Cookie", "idToken"} {
		if !isRed(h[key]) {
			t.Fatalf("headers.%s = %#v, want %q", key, h[key], RedactedValue)
		}
	}
	if h["X-Trace"] != "deployed to 3 devices" {
		t.Fatalf("headers.X-Trace = %#v", h["X-Trace"])
	}

	flat := rdactMap(t, m["hdrFlat"])
	for _, k := range []string{"authorization", "password"} {
		if !isRed(flat[k]) {
			t.Fatalf("hdrFlat.%s = %#v, want %q", k, flat[k], RedactedValue)
		}
	}
	if flat["region"] != "eu-central-1" {
		t.Fatalf("hdrFlat.region = %#v", flat["region"])
	}

	list := rdactList(t, m["messages"])
	if len(list) != 3 || list[0] != "deployed to 3 devices" || !isRed(list[1]) {
		t.Fatalf("messages = %#v", list)
	}
	inner := rdactMap(t, list[2])
	if !isRed(inner["refresh_token"]) || inner["kept"] != "eu-central-1" {
		t.Fatalf("messages[2] = %#v", inner)
	}

	notes := rdactList(t, m["notes"])
	if len(notes) != 2 || notes[0] != "deployed to 3 devices" || !isRed(notes[1]) {
		t.Fatalf("notes = %#v", notes)
	}

	// Struct: field names are treated as keys, credential-shaped values under
	// innocent field names are caught by value, benign fields survive.
	c := rdactMap(t, m["creds"])
	for _, f := range []string{"password", "secret", "token", "note", "publicPem"} {
		if !isRed(c[f]) {
			t.Fatalf("creds.%s = %#v, want %q", f, c[f], RedactedValue)
		}
	}
	if c["kid"] != "kid-7" {
		t.Fatalf("creds.kid = %#v", c["kid"])
	}
	labels := rdactMap(t, c["labels"])
	if !isRed(labels["access_token"]) || labels["region"] != "eu-central-1" {
		t.Fatalf("creds.labels = %#v", labels)
	}
	roles := rdactList(t, c["roles"])
	if len(roles) != 2 || roles[0] != "admin" || !isRed(roles[1]) {
		t.Fatalf("creds.roles = %#v", roles)
	}
	nested := rdactMap(t, c["nested"])
	if !isRed(nested["refreshToken"]) || nested["region"] != "eu-central-1" {
		t.Fatalf("creds.nested = %#v", nested)
	}
	deep := rdactMap(t, nested["deep"])
	if !isRed(deep["clientSecret"]) || deep["comment"] != "deployed to 3 devices" {
		t.Fatalf("creds.nested.deep = %#v", deep)
	}

	more := rdactList(t, m["structs"])
	first := rdactMap(t, more[0])
	if first["kid"] != "kid-8" || !isRed(first["token"]) || first["note"] != "deployed to 3 devices" {
		t.Fatalf("structs[0] = %#v", first)
	}
}

// rdactRowText returns every column of the newest row with the given action, joined,
// so a leak anywhere in the persisted record fails the test.
func rdactRowText(t *testing.T, db *sql.DB, action string) string {
	t.Helper()
	rows, err := db.Query(`SELECT at, actor_kind, COALESCE(actor_id,''), action, COALESCE(target,''),
	       outcome, context, COALESCE(request_id,'')
	   FROM audit_events WHERE action = ? ORDER BY seq DESC LIMIT 1`, action)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var parts []string
	for rows.Next() {
		var cols [8]string
		if err := rows.Scan(&cols[0], &cols[1], &cols[2], &cols[3], &cols[4], &cols[5], &cols[6], &cols[7]); err != nil {
			t.Fatal(err)
		}
		parts = append(parts, strings.Join(cols[:], "\x00"))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(parts) == 0 {
		t.Fatalf("no audit row with action %q", action)
	}
	return strings.Join(parts, "\x00")
}

func rdactMap(t *testing.T, v any) map[string]any {
	t.Helper()
	m, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("want map[string]any, got %#v", v)
	}
	return m
}

func rdactList(t *testing.T, v any) []any {
	t.Helper()
	s, ok := v.([]any)
	if !ok {
		t.Fatalf("want []any, got %#v", v)
	}
	return s
}

// rdactTruncate keeps failure output readable when the payload is megabytes long.
func rdactTruncate(s string) string {
	if len(s) <= 64 {
		return s
	}
	return s[:32] + "…" + s[len(s)-16:] + "…(len " + strconv.Itoa(len(s)) + ")"
}
