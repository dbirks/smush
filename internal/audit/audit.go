// Package audit appends to the audit_events table (docs/ARCHITECTURE.md §5,
// SMUSH_IMPLEMENTATION_SPEC.md §6): who did what, with redacted context, in seq order.
//
// The table is append-only at the schema level (update/delete triggers in
// internal/store/migrations/001_init.sql); this package only ever inserts.
package audit

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/dbirks/smush/internal/httpx"
)

// Outcomes permitted by the audit_events CHECK constraint.
const (
	OK     = "ok"
	Denied = "denied"
	Error  = "error"
)

// RedactedValue replaces anything that looks like a credential.
const RedactedValue = "[redacted]"

// Event is one audit record. ActorKind/ActorID/RequestID are taken from the context
// (httpx.ActorFrom / httpx.RequestID) when left empty; Context is always redacted.
type Event struct {
	Seq       int64          `json:"seq"`
	At        time.Time      `json:"at"`
	ActorKind string         `json:"actorKind"`
	ActorID   string         `json:"actorId,omitempty"`
	Action    string         `json:"action"`
	Target    string         `json:"target,omitempty"`
	Outcome   string         `json:"outcome"`
	Context   map[string]any `json:"context,omitempty"`
	RequestID string         `json:"requestId,omitempty"`
}

// Log appends events to db.
type Log struct {
	db  *sql.DB
	now func() time.Time
}

// New returns a log writing to db. A nil clock falls back to wall time.
func New(db *sql.DB, now func() time.Time) *Log {
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	return &Log{db: db, now: now}
}

// Record appends e. The caller's Event is not mutated; read Seq back from List.
func (l *Log) Record(ctx context.Context, e Event) error {
	row, err := l.prepare(ctx, e)
	if err != nil {
		return err
	}
	if _, err := l.db.ExecContext(ctx, insertSQL, row...); err != nil {
		return fmt.Errorf("audit: record: %w", err)
	}
	return nil
}

// RecordTx appends e inside tx, so the event commits or rolls back with the change
// it describes.
func (l *Log) RecordTx(ctx context.Context, tx *sql.Tx, e Event) error {
	if tx == nil {
		return l.Record(ctx, e)
	}
	row, err := l.prepare(ctx, e)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, insertSQL, row...); err != nil {
		return fmt.Errorf("audit: record tx: %w", err)
	}
	return nil
}

const insertSQL = `INSERT INTO audit_events
	(at, actor_kind, actor_id, action, target, outcome, context, request_id)
	VALUES (?, ?, ?, ?, ?, ?, ?, ?)`

// prepare validates the event and flattens it into insert arguments.
func (l *Log) prepare(ctx context.Context, e Event) ([]any, error) {
	if strings.TrimSpace(e.Action) == "" {
		return nil, httpx.Errorf(httpx.CodeInvalidArgument, "audit: event action is required")
	}
	switch e.Outcome {
	case "":
		e.Outcome = OK
	case OK, Denied, Error:
	default:
		return nil, httpx.Errorf(httpx.CodeInvalidArgument, "audit: outcome must be ok, denied or error, got %q", e.Outcome)
	}
	if e.ActorKind == "" || e.ActorID == "" {
		actor := httpx.ActorFrom(ctx)
		if e.ActorKind == "" {
			e.ActorKind = string(actor.Kind)
		}
		if e.ActorID == "" {
			e.ActorID = actor.ID
		}
	}
	if e.RequestID == "" {
		e.RequestID = httpx.RequestID(ctx)
	}
	if e.At.IsZero() {
		e.At = l.now()
	}
	ctxJSON, err := marshalContext(Redact(e.Context))
	if err != nil {
		return nil, err
	}
	return []any{
		e.At.UTC().Format(time.RFC3339Nano),
		e.ActorKind,
		nullStr(e.ActorID),
		e.Action,
		nullStr(e.Target),
		e.Outcome,
		ctxJSON,
		nullStr(e.RequestID),
	}, nil
}

func marshalContext(m map[string]any) (string, error) {
	if len(m) == 0 {
		return "{}", nil
	}
	b, err := json.Marshal(m)
	if err != nil {
		return "", httpx.Errorf(httpx.CodeInvalidArgument, "audit: context is not serialisable: %v", err)
	}
	return string(b), nil
}

func nullStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// Query filters List. Empty fields are unconstrained; all filters are exact matches
// combined with AND.
type Query struct {
	Action   string
	ActorID  string
	Target   string
	Outcome  string
	AfterSeq int64 // exclusive cursor: return events with seq > AfterSeq
	Limit    int   // default 50, max 100
}

// List returns up to q.Limit events in seq order and the seq to resume from (0 when
// the page was the last one).
func (l *Log) List(ctx context.Context, q Query) ([]Event, int64, error) {
	limit := q.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 100 {
		limit = 100
	}
	where := []string{"seq > ?"}
	args := []any{q.AfterSeq}
	for _, f := range []struct{ col, val string }{
		{"action", q.Action},
		{"actor_id", q.ActorID},
		{"target", q.Target},
		{"outcome", q.Outcome},
	} {
		if f.val != "" {
			where = append(where, f.col+" = ?")
			args = append(args, f.val)
		}
	}
	args = append(args, limit+1) // one extra row tells us whether there is a next page
	rows, err := l.db.QueryContext(ctx,
		`SELECT seq, at, actor_kind, actor_id, action, target, outcome, context, request_id
		   FROM audit_events WHERE `+strings.Join(where, " AND ")+` ORDER BY seq ASC LIMIT ?`,
		args...)
	if err != nil {
		return nil, 0, fmt.Errorf("audit: list: %w", err)
	}
	defer rows.Close()

	out := make([]Event, 0, limit)
	for rows.Next() {
		var (
			e               Event
			at              string
			actorID, target sql.NullString
			requestID       sql.NullString
			contextJSON     string
		)
		if err := rows.Scan(&e.Seq, &at, &e.ActorKind, &actorID, &e.Action, &target, &e.Outcome, &contextJSON, &requestID); err != nil {
			return nil, 0, fmt.Errorf("audit: list scan: %w", err)
		}
		e.ActorID, e.Target, e.RequestID = actorID.String, target.String, requestID.String
		if t, terr := time.Parse(time.RFC3339Nano, at); terr == nil {
			e.At = t
		}
		e.Context = unmarshalContext(contextJSON)
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("audit: list rows: %w", err)
	}
	var next int64
	if len(out) > limit {
		out = out[:limit]
		next = out[limit-1].Seq
	}
	return out, next, nil
}

func unmarshalContext(s string) map[string]any {
	m := map[string]any{}
	if s == "" {
		return m
	}
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	if err := dec.Decode(&m); err != nil {
		return map[string]any{"unparsed": s}
	}
	return m
}

// secretKeyRe matches context keys whose value must never be stored.
var secretKeyRe = regexp.MustCompile(`(?i)(secret|token|password|authorization|cookie|key|phrase|code|audio|prompt|dpop)`)

var (
	bearerRe = regexp.MustCompile(`(?i)^\s*bearer\s+\S`)
	pemRe    = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*-----`)
	// blobRe is the whole-string rule for an unbroken standard-or-url-safe base64
	// run (32+ characters, optional "=" padding). '+' and '/' are in the class so a
	// standard-base64 blob is caught as well as a base64url one.
	blobRe = regexp.MustCompile(`^[A-Za-z0-9_\-+/]{32,}={0,3}$`)
	hexRe  = regexp.MustCompile(`^[0-9a-fA-F]{32,}$`)

	// canonicalUUIDRe matches a canonical 8-4-4-4-12 UUID, lower- or upper-case hex,
	// any version and variant. Dashes are inside blobRe's class, so a session, app or
	// device id (all UUIDv7 in this platform) used to be swallowed by the blob rule and
	// the audit trail lost the identifier that makes a record actionable. Only the blob
	// rule is exempted: the shape is anchored end to end, so a UUID embedded in a longer
	// opaque string stays a blob, and redactValue still blanks the value first whenever
	// the key is secret-named (`token: <uuid>` is redacted).
	canonicalUUIDRe = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

	// credentialShapeRe finds credential-shaped substrings anywhere inside a string,
	// so a token embedded in prose or a bare JWT under an innocent key cannot slip
	// through. The smush_/Bearer/DPoP alternatives mirror the platform token shapes of
	// internal/obs secretValue; Bearer and DPoP stay case-sensitive (scheme spelling)
	// so ordinary prose such as "retry-after bearer x" is not blanked, while the
	// anchored bearerRe still blanks a lowercase scheme at the start of a value.
	// The separator class is spelled out (ASCII whitespace plus U+00A0, U+1680,
	// U+2000-U+200A, U+202F, U+205F, U+3000) instead of \s, because Go's RE2 \s is
	// ASCII-only while the Apple host's ICU \s is not: `Bearer`+U+00A0+`secret` used to
	// be redacted on Apple and left visible here. The value half is the negation of the
	// same class, so a run of separators alone never counts as a credential.
	// Go's regexp is linear-time, so unanchored alternation carries no ReDoS risk.
	credentialShapeRe = regexp.MustCompile(`(?i:smush_[a-z]+_[A-Za-z0-9_-]{16,})` +
		`|Bearer[ \t\n\x0B\f\r\x{00A0}\x{1680}\x{2000}-\x{200A}\x{202F}\x{205F}\x{3000}]+[^ \t\n\x0B\f\r\x{00A0}\x{1680}\x{2000}-\x{200A}\x{202F}\x{205F}\x{3000}]+` +
		`|DPoP[ \t\n\x0B\f\r\x{00A0}\x{1680}\x{2000}-\x{200A}\x{202F}\x{205F}\x{3000}]+[^ \t\n\x0B\f\r\x{00A0}\x{1680}\x{2000}-\x{200A}\x{202F}\x{205F}\x{3000}]+` +
		// three base64url segments, header starting like a JSON object (eyJ)
		`|eyJ[A-Za-z0-9_-]{6,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}`)
)

// Redact returns a deep copy of m with credential-looking values replaced by
// RedactedValue: values under a secret-ish key, and strings that look like or
// contain a bearer/DPoP token, a smush_* platform token, a bare JWT, a PEM block
// or a long base64url/base64/hex blob. A value that is exactly a canonical UUID is
// kept: it is an identifier (session, app, device), not a credential, and the blob
// rule alone is what exempts it.
//
// Best-effort by design (spec §O-01): callers must not put raw secrets in Context in
// the first place, and values that are neither JSON containers nor strings are
// returned as they came in.
func Redact(m map[string]any) map[string]any {
	if m == nil {
		return nil
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = redactValue(v, k)
	}
	return out
}

func redactValue(v any, key string) any {
	if secretKeyRe.MatchString(key) {
		return RedactedValue
	}
	switch t := v.(type) {
	case nil:
		return nil
	case string:
		return redactString(t)
	case map[string]any:
		return Redact(t)
	case map[string]string:
		out := make(map[string]string, len(t))
		for k, val := range t {
			if secretKeyRe.MatchString(k) {
				out[k] = RedactedValue
				continue
			}
			out[k] = redactString(val)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, el := range t {
			out[i] = redactValue(el, "")
		}
		return out
	case []string:
		out := make([]string, len(t))
		for i, el := range t {
			out[i] = redactString(el)
		}
		return out
	case []map[string]any:
		out := make([]any, len(t))
		for i, el := range t {
			out[i] = Redact(el)
		}
		return out
	case json.Number, bool, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64,
		float32, float64, time.Time:
		return t
	default:
		// structs, nested slices, custom string types: normalise through JSON so
		// their field names get the same key treatment.
		return redactOther(v)
	}
}

// redactOther rewrites anything that is not already a JSON scalar/container, so
// struct field names and slice elements get the same treatment as map keys. Values
// that cannot be serialised at all are dropped rather than printed raw.
func redactOther(v any) any {
	b, err := json.Marshal(v)
	if err != nil {
		return RedactedValue
	}
	var decoded any
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.UseNumber()
	if err := dec.Decode(&decoded); err != nil {
		return RedactedValue
	}
	// a bare JSON string/number came back from Decode; only strings can leak secrets
	if s, ok := decoded.(string); ok {
		return redactString(s)
	}
	if n, ok := decoded.(json.Number); ok {
		return n
	}
	return redactValue(decoded, "")
}

// redactString blanks s when it looks like a credential, else returns it unchanged.
func redactString(s string) string {
	if s == "" {
		return s
	}
	if strings.Contains(s, "smush_adm_") || credentialShapeRe.MatchString(s) {
		return RedactedValue
	}
	if bearerRe.MatchString(s) || pemRe.MatchString(s) {
		return RedactedValue
	}
	if len(s) >= 32 && blobRe.MatchString(s) && !isCanonicalUUID(s) {
		// long unbroken run of base64 characters: keys, digests, JWEs
		if hexRe.MatchString(s) || strings.ContainsAny(s, "-_=+/") || hasDigit(s) {
			return RedactedValue
		}
	}
	return s
}

// isCanonicalUUID reports whether s is exactly a canonical 8-4-4-4-12 UUID, in
// either hex case and any version/variant. It only ever exempts a value from the
// blob rule: secret-named keys (redactValue) and the credential shapes
// (credentialShapeRe, bearerRe, pemRe) are judged before it and are unaffected.
func isCanonicalUUID(s string) bool {
	if len(s) != 36 { // 32 hex digits + 4 dashes, no other length can match
		return false
	}
	return canonicalUUIDRe.MatchString(s)
}

func hasDigit(s string) bool {
	return strings.ContainsAny(s, "0123456789")
}
