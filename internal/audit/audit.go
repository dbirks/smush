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
//
// Set ActorKind/ActorID explicitly only when the identity is server-derived but not yet in the
// context - the case that exists is a successful console login, which is what authenticates the
// actor (see audit.AdminActor). They are not a place for a caller-supplied actor from a body.
//
// Target passes through the same *value* redaction rules as a context value (redactString,
// RR40-005): a credential-shaped target is stored as RedactedValue. The *key* rules do not apply
// to it, because a target carries no key; a server-minted id, secret name or alias is untouched.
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
		// RR40-005: the target is judged by the value rules, so "the trail holds no credential" is
		// held by the redactor and not only by each writer's own validators.
		nullStr(redactString(e.Target)),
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

// sepClass is the Bearer/DPoP separator class, spelled out as a character class body: the
// scalars ICU counts as `\s` (the engine family behind the Apple hosts' NSRegularExpression),
// i.e. ASCII whitespace plus U+0085, U+00A0, U+1680, U+2000-U+200A, U+2028, U+2029, U+202F,
// U+205F and U+3000. Go's and Java's `\s` are ASCII-only, so spelling the class out is what
// makes `Bearer`+a Unicode space+`token` redact the same way on every platform (F-1 of
// docs/research/sanitizer-regex-portability.md, RR31-001). Keep byte-identical with
// internal/obs sepClass and clients/android HostBridge.kt SECRET_SCHEME.
const sepClass = `\t\n\x0B\f\r \x{0085}\x{00A0}\x{1680}\x{2000}-\x{200A}\x{2028}\x{2029}\x{202F}\x{205F}\x{3000}`

// secretKeyWords are the key words whose value must never be stored (RR31-005). They are
// matched as whole key tokens, never as substrings: the previous substring rule blanked the
// value of `keyboard`, `monkey` and `codepage` because those merely *contain* the letters of
// `key` / `code`. isSecretKey splits camelCase, snake_case, kebab-case and dotted keys, so
// `apiKey`, `api_key`, `privateKey`, `tokenType`, `dpopNonce` and `authorization` still redact.
// Plurals are covered by a trailing 's' (max_tokens, signing_keys, secrets). `phc` and `verifier`
// are RR40-006 additions: that is what a stored password hash gets called (PHC format in
// internal/auth, RFC 9126 / SCRAM `verifier`).
var secretKeyWords = map[string]bool{
	"secret": true, "token": true, "password": true, "authorization": true, "cookie": true,
	"key": true, "phrase": true, "code": true, "audio": true, "prompt": true, "dpop": true,
	"phc": true, "verifier": true,
}

// secretWholeKeys are RR40-006 names that redact only when the key *is* the word (in its glued
// form), never as one token of a compound name. `hash` and `credential` cannot join secretKeyWords
// as token words: this platform journals content addresses under qualified hash names
// (`manifestHash` in internal/releases/generations.go, `objectHash`/`plainHash`/`oldObjectHash` in
// internal/snapshots), and an object digest is audit metadata, not a credential — the documented
// exception pinned by TestRedact and TestAuditRedactsStructsAndLongBlobs. `hashes` is therefore
// listed by hand (the plural of a whole-key word is not derived), and `credentials` is not listed
// at all: that key is a container the redactor walks field by field, which the same test pins.
// A bare `hash`/`hashes`/`credential` key does name the material itself, so it blanks; and any
// value formatted like a password hash blanks whatever its key, by phcRe.
var secretWholeKeys = map[string]bool{"hash": true, "hashes": true, "credential": true}

// isSecretKey reports whether key names a secret: any whole word token of the key is a secret
// word (or one plus a trailing 's'), or the key with its separators removed is such a word -
// the glued form is what keeps the acronym key `DPoP`, which camelCase splitting would tear into
// `D`+`Po`+`P`, redacting.
func isSecretKey(key string) bool {
	for _, tok := range keyTokens(key) {
		if secretWord(tok) {
			return true
		}
	}
	glued := gluedKey(key)
	return secretWord(glued) || secretWholeKeys[glued]
}

// secretWord reports whether tok is a secret word, tolerating a plural 's'.
func secretWord(tok string) bool {
	if secretKeyWords[tok] {
		return true
	}
	return strings.HasSuffix(tok, "s") && secretKeyWords[strings.TrimSuffix(tok, "s")]
}

// keyTokens splits key into lower-cased word tokens: runs of ASCII letters, cut at every other
// byte (digits, '_', '-', '.', ':', spaces) and at camelCase boundaries - before an uppercase
// letter that follows a lowercase one (apiKey -> api, key) and before the closing letter of an
// acronym run that is followed by a lowercase letter (APIKey -> api, key).
func keyTokens(key string) []string {
	var out []string
	start := -1
	for i := 0; i < len(key); i++ {
		c := key[i]
		letter := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
		if !letter {
			if start >= 0 {
				out = append(out, strings.ToLower(key[start:i]))
				start = -1
			}
			continue
		}
		if start >= 0 && c >= 'A' && c <= 'Z' && camelBoundary(key, i) {
			out = append(out, strings.ToLower(key[start:i]))
			start = i
			continue
		}
		if start < 0 {
			start = i
		}
	}
	if start >= 0 {
		out = append(out, strings.ToLower(key[start:]))
	}
	return out
}

// camelBoundary reports whether the letter at i starts a new word. key[i] is uppercase and
// key[i-1] is a letter (any other byte ended the token), so the two splits are a lower-to-upper
// transition and the end of an uppercase run that is followed by a lowercase letter.
func camelBoundary(key string, i int) bool {
	if key[i-1] >= 'a' && key[i-1] <= 'z' {
		return true
	}
	return key[i-1] >= 'A' && key[i-1] <= 'Z' && i+1 < len(key) && key[i+1] >= 'a' && key[i+1] <= 'z'
}

// gluedKey lower-cases key with only its ASCII letters kept; it is what makes a separator-free
// or acronym key such as `DPoP` match a secret word.
func gluedKey(key string) string {
	var b strings.Builder
	for i := 0; i < len(key); i++ {
		if c := key[i]; c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' {
			b.WriteByte(c)
		}
	}
	return strings.ToLower(b.String())
}

var (
	// bearerRe is the value-initial scheme rule. The separator class is spelled out (sepClass)
	// instead of \s, because Go's RE2 \s is ASCII-only while the Apple host's ICU \s is not.
	// Since RR31-002 the scheme half of credentialShapeRe is case-insensitive too, so this
	// anchored rule is belt-and-braces for a value that *begins* with a scheme word.
	bearerRe = regexp.MustCompile(`(?i)^[` + sepClass + `]*bearer[` + sepClass + `]+[^` + sepClass + `]`)
	pemRe    = regexp.MustCompile(`(?s)-----BEGIN [A-Z0-9 ]*-----`)
	// phcRe is the RR40-006 password-hash rule: the PHC framing this platform stores credentials in
	// (`$argon2id$v=19$m=65536,t=3,p=2$<salt>$<digest>`, internal/auth phcEncode) plus the scrypt
	// and bcrypt framings a compatible hash column may carry. It is unanchored, so a hash inside a
	// longer value ("phc in label: $argon2id$…") blanks the whole value, which is what internal/auth
	// password.go assumed of the backstop its comment points at. It is deliberately a separate rule
	// rather than another credentialShapeRe alternative: that regex's alternatives are held
	// byte-identical with internal/obs and the Android/Apple host sanitizers, and a password hash
	// never travels to those surfaces.
	phcRe = regexp.MustCompile(`(?i)\$(?:argon2(?:id|i|d)?|scrypt|2[abxy])\$`)
	// blobRe is the whole-string rule for an unbroken standard-or-url-safe base64
	// run (32+ characters, optional "=" padding). '+' and '/' are in the class so a
	// standard-base64 blob is caught as well as a base64url one. redactString still keeps
	// a run that is pure letters *and* single case (mixedCaseLetters): that is what a long
	// word or identifier looks like.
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
	// internal/obs secretValue, and since RR31-002 the scheme words are case-insensitive
	// there too: a lowercase scheme mid-value ("retry-after bearer x") is a credential
	// shape on every other surface, so audit context values no longer keep it verbatim.
	// The separator class is sepClass - the scalars ICU counts as \s - because Go's RE2 \s
	// is ASCII-only while the Apple host's ICU \s is not: `Bearer`+U+00A0+`secret` used to
	// be redacted on Apple and left visible here (RR31-001 added U+0085/U+2028/U+2029, the
	// three members this class used to drop). The value half is the negation of the same
	// class, so a run of separators alone never counts as a credential.
	// The JWT alternatives match the Apple/Kotlin shape (RR31-003): a dotted run whose
	// header starts like a JSON object (`eyJ` + 4+ base64url chars, so two-segment JWSs
	// count) and a dotless `eyJ` run of 16+ chars, which is what a truncated header looks
	// like. Go RE2 has no lookbehind, so a JWT glued to a word character redacts here while
	// the Apple/Kotlin lookbehind lets it through: the extra redaction is fail-closed.
	// Go's regexp is linear-time, so unanchored alternation carries no ReDoS risk.
	credentialShapeRe = regexp.MustCompile(`(?i:smush_[a-z]+_[A-Za-z0-9_-]{16,})` +
		`|(?i:Bearer)[` + sepClass + `]+[^` + sepClass + `]+` +
		`|(?i:DPoP)[` + sepClass + `]+[^` + sepClass + `]+` +
		`|eyJ[A-Za-z0-9_-]{4,}\.[A-Za-z0-9._+/=-]{4,}` +
		`|eyJ[A-Za-z0-9_-]{13,}`)
)

// Redact returns a deep copy of m with credential-looking values replaced by
// RedactedValue: values under a secret-named key (isSecretKey: a key word such as
// token, secret, password, authorization, cookie, key, phrase, code, audio, prompt
// or dpop appears as a whole token of the key, or the key is itself `hash`, `hashes` or
// `credential`), and strings that look like or contain a bearer/DPoP token (in any
// case), a smush_* platform token, a bare JWT, a PEM block, a password hash in PHC
// form (argon2/scrypt/bcrypt) or a long base64url/base64/hex blob. A value that is
// exactly a canonical UUID is kept: it is an identifier (session, app, device), not a
// credential, and the blob rule alone is what exempts it.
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
	if key != "" && isSecretKey(key) {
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
			if isSecretKey(k) {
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
	if bearerRe.MatchString(s) || pemRe.MatchString(s) || phcRe.MatchString(s) {
		return RedactedValue
	}
	if len(s) >= 32 && blobRe.MatchString(s) && !isCanonicalUUID(s) {
		// long unbroken run of base64 characters: keys, digests, JWEs
		if hexRe.MatchString(s) || strings.ContainsAny(s, "-_=+/") || hasDigit(s) || mixedCaseLetters(s) {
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

// mixedCaseLetters reports whether s holds both a lowercase and an uppercase ASCII letter.
// It is the RR31-004 half of the blob rule: every other test (a hex run, a base64 punctuation
// character, a digit) fails for a run of *pure* letters, which used to survive unredacted - a
// 40-letter base64 blob such as "abcdefghijklmnopqrstuvwxyzABCDEFGHIJ" was stored verbatim.
// A random base64 run of that length is mixed case with probability 1 - 2^-31, because each of
// its 32+ letters is upper or lower with equal odds, so a single-case run is the shape of a word
// or an identifier and the audit trail must keep it readable. A generator that emits 32+ letters
// in one case is the residual this exemption leaves open: the same best-effort direction the spec
// allows (O-01), and such a value is still judged by every other rule.
func mixedCaseLetters(s string) bool {
	var lower, upper bool
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c >= 'a' && c <= 'z':
			lower = true
		case c >= 'A' && c <= 'Z':
			upper = true
		}
		if lower && upper {
			return true
		}
	}
	return false
}
