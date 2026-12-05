package appconfig

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/audit"
	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/testutil"
)

// Coverage tests for the security-relevant paths of CFG-01: the config-schema subset validator
// (unknown keywords, secret-alias shape, length/range limits, defaults), instance validation
// (unknown/missing/out-of-range values), secret binding separation, fail-closed behaviour on
// corrupt or unreadable stored rows, transient write-conflict retries, and the admin HTTP surface.
// They are written against observable behaviour only; no production code is touched.

// ---------- helpers ----------

func problemOf(t *testing.T, err error) *httpx.Problem {
	t.Helper()
	if err == nil {
		t.Fatal("want an error, got nil")
	}
	var p *httpx.Problem
	if !errors.As(err, &p) || p == nil {
		t.Fatalf("want *httpx.Problem, got %T: %v", err, err)
	}
	return p
}

// fieldErrors pulls the field list out of an invalid-configuration problem.
func fieldErrors(t *testing.T, err error) []FieldError {
	t.Helper()
	p := problemOf(t, err)
	if p.Code != httpx.CodeInvalidArgument {
		t.Fatalf("code = %s (%v), want INVALID_ARGUMENT", p.Code, err)
	}
	raw, ok := p.Details["fields"]
	if !ok {
		t.Fatalf("problem has no details.fields: %+v", p)
	}
	errs, ok := raw.([]FieldError)
	if !ok {
		t.Fatalf("details.fields = %T, want []FieldError", raw)
	}
	return errs
}

func paths(errs []FieldError) []string {
	out := make([]string, len(errs))
	for i, e := range errs {
		out[i] = e.Path + ": " + e.Message
	}
	return out
}

func quoteStrings(in []string) []any {
	out := make([]any, len(in))
	for i, s := range in {
		out[i] = s
	}
	return out
}

// dbFile returns the absolute SQLite file behind an open database.
func dbFile(t *testing.T, db *sql.DB) string {
	t.Helper()
	var name, file string
	if err := db.QueryRow(`SELECT name, file FROM pragma_database_list WHERE name='main'`).Scan(&name, &file); err != nil {
		t.Fatal(err)
	}
	if file == "" {
		t.Fatalf("database %q is not file-backed", name)
	}
	return file
}

// closedDB is a handle every statement fails on ("sql: database is closed"), used to drive the
// error-propagation branches without corrupting a real database.
func closedDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	return db
}

// failDevices answers app-level reads from ok and fails device-scoped reads, to drive the
// device-branch error path of effective() with an otherwise healthy connection.
type failDevices struct {
	ok   *sql.DB
	down *sql.DB
}

func (f failDevices) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	if dev, _ := args[1].(*string); dev != nil {
		return f.down.QueryRowContext(ctx, query, args...)
	}
	return f.ok.QueryRowContext(ctx, query, args...)
}

// ---------- schema parsing / check() ----------

var (
	alias64 = strings.Repeat("ab", 32) // exactly at the aliasRE length limit
	alias65 = strings.Repeat("ab", 32) + "c"
)

func TestCoverageSchemaParseRejections(t *testing.T) {
	cases := []struct{ name, schema, want string }{
		// parse(): only a JSON object survives Unmarshal.
		{"empty body", ``, "schema must be a JSON object"},
		{"not json", `{`, "schema must be a JSON object"},
		{"json null", `null`, "schema must be a JSON object"},
		{"json array", `["type"]`, "schema must be a JSON object"},
		{"json string", `"object"`, "schema must be a JSON object"},
		{"json number", `7`, "schema must be a JSON object"},
		{"trailing data", `{"type":"object"} {}`, "schema must be a JSON object"},
		// the root must itself be an object schema
		{"root not object", `{"type":"string"}`, "root schema must be object"},
		{"root type missing", `{}`, "invalid type at $"},
		{"root type not a string", `{"type":123,"properties":{}}`, "invalid type at $"},
		{"root type unsupported", `{"type":"array"}`, "invalid type at $"},
		{"root type null", `{"type":null}`, "invalid type at $"},
		// unknown keywords are refused rather than ignored (allowlist, not denylist)
		{"unknown keyword", `{"type":"object","patternProperties":{}}`, "unsupported schema keyword patternProperties at $"},
		{"ref keyword", `{"type":"object","$ref":"#/x"}`, "unsupported schema keyword $ref at $"},
		{"nested unknown keyword", `{"type":"object","properties":{"a":{"type":"string","format":"uri"}}}`, "unsupported schema keyword format at $.a"},
		{"property not an object", `{"type":"object","properties":{"a":true}}`, "invalid property a"},
		{"nested bad type", `{"type":"object","properties":{"a":{"type":"object","properties":{"b":{"type":"set"}}}}}`, "invalid type at $.a.b"},
		// x-smush-secret must be an alias-safe name on a string property
		{"secret on non-string", `{"type":"object","properties":{"s":{"type":"number","x-smush-secret":"vault"}}}`, "invalid secret annotation at $.s"},
		{"secret uppercase", `{"type":"object","properties":{"s":{"type":"string","x-smush-secret":"Vault"}}}`, "invalid secret annotation at $.s"},
		{"secret empty", `{"type":"object","properties":{"s":{"type":"string","x-smush-secret":""}}}`, "invalid secret annotation at $.s"},
		{"secret leading dash", `{"type":"object","properties":{"s":{"type":"string","x-smush-secret":"-vault"}}}`, "invalid secret annotation at $.s"},
		{"secret with slash", `{"type":"object","properties":{"s":{"type":"string","x-smush-secret":"vault/../other"}}}`, "invalid secret annotation at $.s"},
		{"secret with space", `{"type":"object","properties":{"s":{"type":"string","x-smush-secret":"vault other"}}}`, "invalid secret annotation at $.s"},
		{"secret too long", `{"type":"object","properties":{"s":{"type":"string","x-smush-secret":"` + alias65 + `"}}}`, "invalid secret annotation at $.s"},
		{"secret not a string", `{"type":"object","properties":{"s":{"type":"string","x-smush-secret":42}}}`, "invalid secret annotation at $.s"},
		// length/range keywords: numeric, integral where required, and only on matching types
		{"minLength string", `{"type":"object","properties":{"s":{"type":"string","minLength":"3"}}}`, "invalid minLength at $.s"},
		{"minLength negative", `{"type":"object","properties":{"s":{"type":"string","minLength":-1}}}`, "invalid minLength at $.s"},
		{"minLength fractional", `{"type":"object","properties":{"s":{"type":"string","minLength":1.5}}}`, "invalid minLength at $.s"},
		{"maxLength on number", `{"type":"object","properties":{"n":{"type":"number","maxLength":3}}}`, "invalid maxLength at $.n"},
		{"minimum on string", `{"type":"object","properties":{"s":{"type":"string","minimum":1}}}`, "invalid minimum at $.s"},
		{"maximum on boolean", `{"type":"object","properties":{"b":{"type":"boolean","maximum":1}}}`, "invalid maximum at $.b"},
		{"minLength on object", `{"type":"object","properties":{"o":{"type":"object","minLength":1,"properties":{}}}}`, "invalid minLength at $.o"},
		// enum must be a non-empty array
		{"enum not array", `{"type":"object","properties":{"s":{"type":"string","enum":"a"}}}`, "invalid enum at $.s"},
		{"enum empty", `{"type":"object","properties":{"s":{"type":"string","enum":[]}}}`, "invalid enum at $.s"},
		// object keywords
		{"properties not object", `{"type":"object","properties":"a"}`, "invalid properties at $"},
		{"properties null", `{"type":"object","properties":null}`, "invalid properties at $"},
		{"required not array", `{"type":"object","properties":{"a":{"type":"string"}},"required":{"a":true}}`, "invalid required at $"},
		{"required unknown name", `{"type":"object","properties":{"a":{"type":"string"}},"required":["b"]}`, "invalid required property at $"},
		{"required element not string", `{"type":"object","properties":{"a":{"type":"string"}},"required":[7]}`, "invalid required property at $"},
		{"required without properties", `{"type":"object","required":["a"]}`, "invalid required property at $"},
		{"object keywords on string", `{"type":"object","properties":{"s":{"type":"string","properties":{}}}}`, "object keywords on non-object at $.s"},
		{"object keywords on boolean", `{"type":"object","properties":{"b":{"type":"boolean","required":[]}}}`, "object keywords on non-object at $.b"},
		// defaults are validated like any other instance value
		{"default wrong type", `{"type":"object","properties":{"s":{"type":"string","default":7}}}`, "invalid default at $.s"},
		{"default too short", `{"type":"object","properties":{"s":{"type":"string","minLength":2,"default":"x"}}}`, "invalid default at $.s"},
		{"default too long", `{"type":"object","properties":{"s":{"type":"string","maxLength":2,"default":"xyz"}}}`, "invalid default at $.s"},
		{"default not integer", `{"type":"object","properties":{"i":{"type":"integer","default":1.5}}}`, "invalid default at $.i"},
		{"default not bool", `{"type":"object","properties":{"b":{"type":"boolean","default":"true"}}}`, "invalid default at $.b"},
		{"default not in enum", `{"type":"object","properties":{"s":{"type":"string","enum":["a","b"],"default":"c"}}}`, "invalid default at $.s"},
		{"default bad secret alias", `{"type":"object","properties":{"s":{"type":"string","x-smush-secret":"vault","default":"Not An Alias!"}}}`, "invalid default at $.s"},
		{"nested default invalid", `{"type":"object","properties":{"o":{"type":"object","properties":{"s":{"type":"string"},"r":{"type":"string"}},"required":["r"],"default":{"s":"x"}}}}`, "invalid default at $.o"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := ValidateSchema(json.RawMessage(c.schema))
			p := problemOf(t, err)
			if p.Code != httpx.CodeInvalidArgument {
				t.Errorf("code = %s, want INVALID_ARGUMENT", p.Code)
			}
			if !strings.Contains(p.Message, c.want) {
				t.Errorf("message = %q, want substring %q", p.Message, c.want)
			}
			// Defaults and Validate share the same parser, so a rejected schema must fail them too.
			if d, e := Defaults(json.RawMessage(c.schema)); e == nil || d != nil {
				t.Errorf("Defaults accepted a rejected schema: %v, %v", d, e)
			}
			if got := Validate(json.RawMessage(c.schema), map[string]any{}); len(got) != 1 || got[0].Path != "$" {
				t.Errorf("Validate on rejected schema = %+v, want one error at $", got)
			}
		})
	}
}

func TestCoverageSchemaParseAcceptsBoundaries(t *testing.T) {
	accepted := []string{
		`{"type":"object"}`,
		`{"type":"object","properties":{},"required":[]}`,
		// 64-character alias is exactly at the limit; single character and ._ - separators are legal.
		`{"type":"object","properties":{"s":{"type":"string","x-smush-secret":"` + alias64 + `"}}}`,
		`{"type":"object","properties":{"s":{"type":"string","x-smush-secret":"v"}}}`,
		`{"type":"object","properties":{"s":{"type":"string","x-smush-secret":"a.b_c-d1"}}}`,
		`{"type":"object","properties":{"s":{"type":"string","minLength":0,"maxLength":0,"default":""}}}`,
		`{"type":"object","properties":{"n":{"type":"number","minimum":-2.5,"maximum":3.5,"default":0.5}}}`,
		`{"type":"object","properties":{"i":{"type":"integer","enum":[1,2],"default":2}}}`,
		`{"type":"object","properties":{"b":{"type":"boolean","default":false}}}`,
		// a secret property may carry no default: the alias arrives through config set.
		`{"type":"object","properties":{"g":{"type":"object","properties":{"s":{"type":"string","x-smush-secret":"vault"}},"required":[]},"t":{"type":"string","enum":["x","y"],"default":"x"}},"required":["t"],"default":{"t":"x"}}`,
	}
	for i, s := range accepted {
		if e := ValidateSchema(json.RawMessage(s)); e != nil {
			t.Errorf("case %d rejected: %v", i, e)
		}
	}
}

// A schema deeper than encoding/json's nesting limit must be refused by the parser instead of
// recursing forever, and a moderately deep schema must still validate through check().
//
// RR34-003 narrowed the "moderately deep" half of this: `check` now refuses at the same 64 nodes
// the hosts do (`MAX_NESTING` in `ConfigSchema.kt`, the depth guard in `ReleaseCache.swift`), so a
// schema over that bound must be refused by the control plane rather than stored and synced to two
// hosts that will each drop it. The 400-level acceptance this test used to pin was exactly that
// divergence; `TestSchemaKeywordsDepthBoundMatchesHosts` in keywords_test.go pins the new bound.
func TestCoverageSchemaDepthBounded(t *testing.T) {
	nest := func(depth int, leaf string) string {
		var b strings.Builder
		for i := 0; i < depth; i++ {
			b.WriteString(`{"type":"object","properties":{"a":`)
		}
		b.WriteString(leaf)
		b.WriteString(strings.Repeat("}}", depth))
		return b.String()
	}
	// 63 wrappers plus the leaf are 64 nodes: still inside the bound both hosts apply.
	if e := ValidateSchema(json.RawMessage(nest(63, `{"type":"string"}`))); e != nil {
		t.Fatalf("64-node schema rejected: %v", e)
	}
	if d, e := Defaults(json.RawMessage(nest(63, `{"type":"string"}`))); e != nil || len(d) != 0 {
		t.Fatalf("64-node defaults = %v, %v", d, e)
	}
	// One node more is refused with the depth message, not as a parse failure.
	err := ValidateSchema(json.RawMessage(nest(64, `{"type":"string"}`)))
	if p := problemOf(t, err); p.Code != httpx.CodeInvalidArgument || !strings.Contains(p.Message, "nested deeper than 64") {
		t.Fatalf("65-node schema = %+v, refused with the depth message: %v", p, err)
	}
	err = ValidateSchema(json.RawMessage(nest(20000, `{"type":"string"}`)))
	p := problemOf(t, err)
	if p.Code != httpx.CodeInvalidArgument || !strings.Contains(p.Message, "schema must be a JSON object") {
		t.Fatalf("20000-level schema = %+v, refused with the generic parse message: %v", p, err)
	}
}

// ---------- defaults ----------

func TestCoverageDefaultsAreClonedNotAliased(t *testing.T) {
	schema := json.RawMessage(`{"type":"object","properties":{
		"top":{"type":"string","default":"t"},
		"num":{"type":"integer","default":3},
		"unset":{"type":"string"},
		"preset":{"type":"object","properties":{"k":{"type":"string"}},"default":{"k":"explicit"}},
		"group":{"type":"object","properties":{"host":{"type":"string","default":"h"},"port":{"type":"integer","default":80}}},
		"emptyGroup":{"type":"object","properties":{"x":{"type":"string"}}}
	}}`)
	want := map[string]any{
		"top":    "t",
		"num":    float64(3),
		"preset": map[string]any{"k": "explicit"},
		"group":  map[string]any{"host": "h", "port": float64(80)},
	}
	first, e := Defaults(schema)
	if e != nil {
		t.Fatal(e)
	}
	if !reflect.DeepEqual(first, want) {
		t.Fatalf("defaults = %#v, want %#v", first, want)
	}
	// Callers must not be able to poison the schema-derived defaults through the returned map.
	first["top"] = "mutated"
	first["group"].(map[string]any)["host"] = "mutated"
	first["preset"].(map[string]any)["k"] = "mutated"
	delete(first, "num")
	second, e := Defaults(schema)
	if e != nil {
		t.Fatal(e)
	}
	if !reflect.DeepEqual(second, want) {
		t.Fatalf("defaults were aliased into the caller's map: %#v", second)
	}
	// Defaults must be returned by value even inside one call, and never written through into the
	// parsed schema tree the service keeps handing around.
	m := mustParse(t, schema)
	a, b := defaults(m), defaults(m)
	a["group"].(map[string]any)["host"] = "clobber"
	a["preset"].(map[string]any)["k"] = "clobber"
	if !reflect.DeepEqual(b, want) {
		t.Fatalf("defaults() shares nested maps between calls: %#v", b)
	}
	if !reflect.DeepEqual(m["properties"].(map[string]any)["preset"].(map[string]any)["default"], map[string]any{"k": "explicit"}) {
		t.Fatalf("defaults() wrote through into the parsed schema: %#v", m)
	}
	// A schema with no defaults yields an empty, non-nil map.
	none, e := Defaults(json.RawMessage(`{"type":"object","properties":{"s":{"type":"string"}}}`))
	if e != nil || none == nil || len(none) != 0 {
		t.Fatalf("no-default schema = %#v, %v", none, e)
	}
}

func mustParse(t *testing.T, schema json.RawMessage) map[string]any {
	t.Helper()
	m, e := parse(schema)
	if e != nil {
		t.Fatal(e)
	}
	return m
}

// ---------- instance validation ----------

func TestCoverageValidateFieldErrors(t *testing.T) {
	obj := func(properties, required string) string {
		s := `{"type":"object","properties":{` + properties + `}`
		if required != "" {
			s += `,"required":` + required
		}
		return s + `}`
	}
	stringP := `"s":{"type":"string"}`
	cases := []struct {
		name, schema, values string
		want                 []string
	}{
		{"empty object ok", obj(stringP, ""), `{}`, nil},
		{"wrong scalar", obj(stringP, ""), `{"s":5}`, []string{"$.s: must be a string"}},
		{"null string", obj(stringP, ""), `{"s":null}`, []string{"$.s: must be a string"}},
		{"unknown property", obj(stringP, ""), `{"s":"a","extra":1}`, []string{"$.extra: unknown property"}},
		{"missing required", obj(`"s":{"type":"string"},"t":{"type":"string"}`, `["s","t"]`), `{"t":"x"}`, []string{"$.s: is required"}},
		{"too short", obj(`"s":{"type":"string","minLength":3}`, ""), `{"s":"ab"}`, []string{"$.s: is too short"}},
		{"too long", obj(`"s":{"type":"string","maxLength":3}`, ""), `{"s":"abcd"}`, []string{"$.s: is too long"}},
		// length is counted in runes, not bytes: 4 runes fail maxLength 3 although the JSON is 8 bytes.
		{"rune counting", obj(`"s":{"type":"string","maxLength":3}`, ""), `{"s":"αααα"}`, []string{"$.s: is too long"}},
		{"rune counting ok", obj(`"s":{"type":"string","maxLength":3}`, ""), `{"s":"ααα"}`, nil},
		{"secret alias rejected", obj(`"s":{"type":"string","x-smush-secret":"vault"}`, ""), `{"s":"Bearer raw-secret"}`, []string{"$.s: must be an opaque alias"}},
		{"secret alias accepted", obj(`"s":{"type":"string","x-smush-secret":"vault"}`, ""), `{"s":"vault-alias_1"}`, nil},
		{"below minimum", obj(`"n":{"type":"number","minimum":1}`, ""), `{"n":0.5}`, []string{"$.n: is below minimum"}},
		{"above maximum", obj(`"n":{"type":"number","minimum":1,"maximum":10}`, ""), `{"n":10.5}`, []string{"$.n: is above maximum"}},
		{"boundaries inclusive", obj(`"n":{"type":"number","minimum":1,"maximum":10}`, ""), `{"n":1}`, nil},
		{"number must be number", obj(`"n":{"type":"number"}`, ""), `{"n":"3"}`, []string{"$.n: must be a number"}},
		{"integer rejects fraction", obj(`"i":{"type":"integer"}`, ""), `{"i":1.5}`, []string{"$.i: must be a integer"}},
		{"integer rejects string", obj(`"i":{"type":"integer"}`, ""), `{"i":"3"}`, []string{"$.i: must be a integer"}},
		{"integer accepts float form", obj(`"i":{"type":"integer"}`, ""), `{"i":3}`, nil},
		{"boolean wrong type", obj(`"b":{"type":"boolean"}`, ""), `{"b":1}`, []string{"$.b: must be a boolean"}},
		{"boolean accepted", obj(`"b":{"type":"boolean"}`, ""), `{"b":false}`, nil},
		{"enum mismatch", obj(`"e":{"type":"string","enum":["a","b"]}`, ""), `{"e":"c"}`, []string{"$.e: must match an enum value"}},
		{"enum match", obj(`"e":{"type":"string","enum":["a","b"]}`, ""), `{"e":"b"}`, nil},
		{"enum numeric match", obj(`"e":{"type":"integer","enum":[1,2]}`, ""), `{"e":2}`, nil},
		{"object expected", obj(`"o":{"type":"object","properties":{"x":{"type":"string"}}}`, ""), `{"o":"x"}`, []string{"$.o: must be an object"}},
		{"nested unknown", obj(`"o":{"type":"object","properties":{"x":{"type":"string"}}}`, ""), `{"o":{"y":1}}`, []string{"$.o.y: unknown property"}},
		{"nested required", obj(`"o":{"type":"object","properties":{"x":{"type":"string"}},"required":["x"]}`, ""), `{"o":{}}`, []string{"$.o.x: is required"}},
		{"nested leaf", obj(`"o":{"type":"object","properties":{"x":{"type":"string","maxLength":1}}}`, ""), `{"o":{"x":"yy"}}`, []string{"$.o.x: is too long"}},
		{"deep leaf", obj(`"o":{"type":"object","properties":{"g":{"type":"object","properties":{"x":{"type":"boolean"}}}}}`, ""), `{"o":{"g":{"x":1}}}`, []string{"$.o.g.x: must be a boolean"}},
		{"undeclared nested kept", obj(`"o":{"type":"object","properties":{"x":{"type":"string"}}}`, ""), `{"o":{"x":"a","zz":1}}`, []string{"$.o.zz: unknown property"}},
		{"no limits keyword means no bound", obj(`"s":{"type":"string"}`, ""), `{"s":"` + strings.Repeat("x", 10000) + `"}`, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var values map[string]any
			if err := json.Unmarshal([]byte(c.values), &values); err != nil {
				t.Fatal(err)
			}
			got := Validate(json.RawMessage(c.schema), values)
			if len(got) != len(c.want) {
				t.Fatalf("errors = %v, want %v", paths(got), c.want)
			}
			for i := range got {
				if got[i].Path != strings.SplitN(c.want[i], ": ", 2)[0] || got[i].Message != strings.SplitN(c.want[i], ": ", 2)[1] {
					t.Fatalf("error %d = %s: %s, want %s", i, got[i].Path, got[i].Message, c.want[i])
				}
			}
		})
	}
}

func TestCoverageValidateCollectsEveryErrorSortedByPath(t *testing.T) {
	schema := json.RawMessage(`{"type":"object","properties":{
		"b":{"type":"string","minLength":5},
		"a":{"type":"integer"},
		"z":{"type":"boolean"},
		"o":{"type":"object","properties":{"n":{"type":"number"}}}
	},"required":["z"]}`)
	values := map[string]any{
		"b":       "tiny",
		"a":       1.5,
		"o":       map[string]any{"n": "no"},
		"mystery": true,
	}
	got := Validate(schema, values)
	want := []string{
		"$.a: must be a integer",
		"$.b: is too short",
		"$.mystery: unknown property",
		"$.o.n: must be a number",
		"$.z: is required",
	}
	if !reflect.DeepEqual(paths(got), want) {
		t.Fatalf("errors = %v, want %v", paths(got), want)
	}
}

// validate() is reached through parse-guarded entry points only; a non-object instance is still
// rejected rather than panicking on the type assertion.
func TestCoverageValidateRejectsNonObjectInstance(t *testing.T) {
	m := mustParse(t, json.RawMessage(`{"type":"object","properties":{"s":{"type":"string"}}}`))
	for _, v := range []any{"scalar", 1.0, true, []any{}, nil} {
		var errs []FieldError
		validate(m, v, "$", &errs)
		if len(errs) != 1 || errs[0].Path != "$" || errs[0].Message != "must be an object" {
			t.Fatalf("instance %#v -> %+v, want one $. must be an object", v, errs)
		}
	}
	// nil map values behave like an empty object (no unknown keys, required still enforced).
	var errs []FieldError
	validate(m, map[string]any(nil), "$", &errs)
	if len(errs) != 0 {
		t.Fatalf("nil map -> %+v", errs)
	}
}

// Enum membership is compared with reflect.DeepEqual against decoded JSON types, so hand-built Go
// ints do not match; Set/Rollback always feed decoded float64s, but pin the difference explicitly.
func TestCoverageEnumMatchesOnlyDecodedNumbers(t *testing.T) {
	schema := json.RawMessage(`{"type":"object","properties":{"e":{"type":"integer","enum":[1,2]}}}`)
	var decoded map[string]any
	if err := json.Unmarshal([]byte(`{"e":1}`), &decoded); err != nil {
		t.Fatal(err)
	}
	if got := Validate(schema, decoded); len(got) != 0 {
		t.Fatalf("decoded value rejected: %v", paths(got))
	}
	if got := Validate(schema, map[string]any{"e": 1}); len(got) != 1 || got[0].Message != "must match an enum value" {
		t.Fatalf("Go int accepted against a JSON enum: %v", paths(got))
	}
}

func TestCoverageNumberHelpers(t *testing.T) {
	n, ok := number(json.Number("42"))
	if !ok || n != 42 {
		t.Fatalf("json.Number = %v, %v", n, ok)
	}
	if _, ok := number(json.Number("not-a-number")); ok {
		t.Fatal("garbage json.Number accepted")
	}
	if _, ok := number(json.Number("")); ok {
		t.Fatal("empty json.Number accepted")
	}
	if n, ok := number(7); !ok || n != 7 {
		t.Fatalf("int = %v, %v", n, ok)
	}
	for _, bad := range []any{math.NaN(), math.Inf(1), math.Inf(-1), "1", true, nil, []any{1}, map[string]any{}} {
		if _, ok := number(bad); ok {
			t.Fatalf("number(%#v) reported finite", bad)
		}
	}
	// valuesEqual keeps JSON numbers comparable across int/float64/json.Number representations.
	if !valuesEqual(json.Number("1"), 1.0) || !valuesEqual(1, json.Number("1.0")) {
		t.Fatal("numeric equality lost across JSON representations")
	}
	if valuesEqual("1", 1.0) || valuesEqual(nil, 0.0) || !valuesEqual(nil, nil) {
		t.Fatal("valuesEqual confused different kinds")
	}
	if !valuesEqual(map[string]any{"a": 1}, map[string]any{"a": 1}) {
		t.Fatal("valuesEqual rejects equal maps")
	}
}

// ---------- secret binding separation ----------

func TestCoverageSeparateStripsSecretBindings(t *testing.T) {
	m := mustParse(t, json.RawMessage(`{"type":"object","properties":{
		"token":{"type":"string","x-smush-secret":"vault"},
		"plain":{"type":"string"},
		"group":{"type":"object","properties":{"inner":{"type":"string","x-smush-secret":"vault"},"keep":{"type":"string"}}},
		"broken":{"type":"string","x-smush-secret":"vault"}
	}}`))
	values := map[string]any{
		"token":  "vault-token-alias",
		"plain":  "visible",
		"group":  map[string]any{"inner": "vault-inner-alias", "keep": "kept"},
		"broken": float64(42),         // declared secret carrying a non-string: still removed
		"extra":  "not in the schema", // unknown key survives separation untouched
	}
	aliases := map[string]string{}
	separate(m, values, "", aliases)

	if !reflect.DeepEqual(aliases, map[string]string{"token": "vault-token-alias", "group.inner": "vault-inner-alias"}) {
		t.Fatalf("aliases = %v", aliases)
	}
	if _, ok := values["token"]; ok {
		t.Error("secret binding left in values")
	}
	if _, ok := values["broken"]; ok {
		t.Error("malformed secret binding left in values")
	}
	if _, ok := values["group"].(map[string]any)["inner"]; ok {
		t.Error("nested secret binding left in values")
	}
	if values["plain"] != "visible" || values["group"].(map[string]any)["keep"] != "kept" || values["extra"] != "not in the schema" {
		t.Fatalf("separate() dropped or rewrote non-secret entries: %#v", values)
	}
	// The top-level path must be unprefixed and nested paths dotted.
	deeper := mustParse(t, json.RawMessage(`{"type":"object","properties":{"a":{"type":"object","properties":{"b":{"type":"object","properties":{"s":{"type":"string","x-smush-secret":"vault"}}}}}}}`))
	v := map[string]any{"a": map[string]any{"b": map[string]any{"s": "deep-alias"}}}
	al := map[string]string{}
	separate(deeper, v, "", al)
	if al["a.b.s"] != "deep-alias" {
		t.Fatalf("deep aliases = %v", al)
	}
}

// ---------- allocation retry classification ----------

func TestCoverageRetryableAllocation(t *testing.T) {
	cases := []struct {
		err  error
		want bool
	}{
		{nil, false},
		{errors.New("database is locked (5) (SQLITE_BUSY)"), true},
		{errors.New("busy: database is locked"), true},
		{errors.New("constraint failed: UNIQUE constraint failed: app_configs.app_id, app_configs.version (2067)"), true},
		{errors.New("SQLITE_BUSY_SNAPSHOT: database is locked"), true},
		// A foreign-key violation is a real rejection: retrying 24 times would only add latency.
		{errors.New("constraint failed: FOREIGN KEY constraint failed (787)"), false},
		{errors.New("no such table: app_configs"), false},
		{context.Canceled, false},
		{errors.New(""), false},
	}
	for i, c := range cases {
		if got := retryableAllocation(c.err); got != c.want {
			t.Errorf("case %d (%v) = %v, want %v", i, c.err, got, c.want)
		}
	}
}

// ---------- service: input rejection ----------

func TestCoverageSetRejectsMalformedInput(t *testing.T) {
	db := testutil.DB(t)
	newTestApp(t, db, "app")
	ctx := context.Background()
	s := New(db, nil)
	schema := json.RawMessage(`{"type":"object","properties":{
		"name":{"type":"string","minLength":1},
		"token":{"type":"string","x-smush-secret":"vault"},
		"port":{"type":"integer","minimum":1,"maximum":65535}
	},"required":["name"]}`)

	cases := []struct {
		name   string
		values map[string]any
		want   []string
	}{
		{"nil values", nil, nil},
		{"missing required", map[string]any{"port": float64(8080)}, []string{"$.name: is required"}},
		{"empty required", map[string]any{"name": ""}, []string{"$.name: is too short"}},
		{"unknown key", map[string]any{"name": "a", "shell": "id"}, []string{"$.shell: unknown property"}},
		{"port above max", map[string]any{"name": "a", "port": float64(70000)}, []string{"$.port: is above maximum"}},
		{"port fractional", map[string]any{"name": "a", "port": float64(80.5)}, []string{"$.port: must be a integer"}},
		{"nested on scalar", map[string]any{"name": "a", "port": map[string]any{"x": 1}}, []string{"$.port: must be a integer"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ver, diff, err := s.Set(ctx, "app", nil, schema, c.values, "tester", false)
			if ver != 0 || diff != nil {
				t.Fatalf("rejected Set returned version %d diff %v", ver, diff)
			}
			p := problemOf(t, err)
			if p.Code != httpx.CodeInvalidArgument {
				t.Fatalf("code = %s", p.Code)
			}
			if c.want == nil {
				if !strings.Contains(p.Message, "values must be an object") {
					t.Fatalf("message = %q", p.Message)
				}
				return
			}
			if got := paths(fieldErrors(t, err)); !reflect.DeepEqual(got, c.want) {
				t.Fatalf("fields = %v, want %v", got, c.want)
			}
			if h, _ := s.History(ctx, "app", nil); len(h) != 0 {
				t.Fatalf("rejected Set stored %d versions", len(h))
			}
		})
	}
	// A rejected Set must not consume a version number.
	if n, _, err := s.Set(ctx, "app", nil, schema, map[string]any{"name": "first"}, "tester", true); err != nil || n != 1 {
		t.Fatalf("dry run after rejections = %d, %v", n, err)
	}
	// Malformed schemas are refused before any database access.
	for _, bad := range []string{`{"type":"object","properties":"x"}`, `[]`, ``} {
		if _, _, err := s.Set(ctx, "app", nil, json.RawMessage(bad), map[string]any{"name": "a"}, "tester", false); err == nil {
			t.Errorf("Set accepted schema %q", bad)
		}
	}
}

// A stored row that the active schema no longer accepts must surface as an actionable
// configuration error, never as partially applied values (CFG-01 backward incompatibility).
func TestCoverageEffectiveFailsOnSchemaDrift(t *testing.T) {
	db := testutil.DB(t)
	newTestApp(t, db, "app")
	ctx := context.Background()
	s := New(db, nil)
	old := json.RawMessage(`{"type":"object","properties":{"legacy":{"type":"string"},"port":{"type":"integer"}}}`)
	if _, _, err := s.Set(ctx, "app", nil, old, map[string]any{"legacy": "value", "port": float64(80)}, "tester", false); err != nil {
		t.Fatal(err)
	}
	drifted := json.RawMessage(`{"type":"object","properties":{"port":{"type":"integer","maximum":10}},"required":["port"]}`)
	v, a, ver, err := s.Effective(ctx, "app", nil, drifted)
	if v != nil || a != nil || ver != 0 {
		t.Fatalf("drifted Effective = %v, %v, %d", v, a, ver)
	}
	got := paths(fieldErrors(t, err))
	want := []string{"$.legacy: unknown property", "$.port: is above maximum"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("drift errors = %v, want %v", got, want)
	}
	// A required property added since the row was written is reported the same way.
	added := json.RawMessage(`{"type":"object","properties":{"legacy":{"type":"string"},"port":{"type":"integer"},"new":{"type":"string"}},"required":["new"]}`)
	if got := paths(fieldErrors(t, func() error { _, _, _, e := s.Effective(ctx, "app", nil, added); return e }())); !reflect.DeepEqual(got, []string{"$.new: is required"}) {
		t.Fatalf("new required errors = %v", got)
	}
	// Rollback re-validates against the active schema, so a stale version cannot smuggle itself back in.
	strict := json.RawMessage(`{"type":"object","properties":{"legacy":{"type":"string","maxLength":2},"port":{"type":"integer"}}}`)
	if _, err := s.Rollback(ctx, "app", nil, 1, strict, "tester"); err == nil {
		t.Fatal("Rollback restored values the current schema rejects")
	} else if errs := fieldErrors(t, err); len(errs) != 1 || errs[0].Path != "$.legacy" || errs[0].Message != "is too long" {
		t.Fatalf("rollback errors = %v", paths(errs))
	}
	// The untouched row is still readable while the schema stays compatible.
	if v, _, ver, err := s.Effective(ctx, "app", nil, old); err != nil || ver != 1 || v["legacy"] != "value" {
		t.Fatalf("compatible Effective = %v, %d, %v", v, ver, err)
	}
}

// Values that were written by another component (raw SQL, an older release) must not be able to
// make the service return half-parsed configuration or crash.
func TestCoverageCorruptStoredRowsFailClosed(t *testing.T) {
	db := testutil.DB(t)
	newTestApp(t, db, "app")
	newTestDevice(t, db, "dev")
	ctx := context.Background()
	s := New(db, nil)
	schema := json.RawMessage(`{"type":"object","properties":{"name":{"type":"string"}}}`)
	corrupt := []string{`{`, `[1,2]`, `"scalar"`, ``}
	for i, v := range corrupt {
		if _, err := db.Exec(`INSERT INTO app_configs(id,app_id,device_id,version,values_json,created_by,created_at) VALUES(?,?,NULL,?,?,'raw','now')`,
			fmt.Sprintf("row-%d", i), "app", i+1, v); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.History(ctx, "app", nil); err == nil {
		t.Fatal("History accepted a corrupt row")
	}
	if _, _, _, err := s.Effective(ctx, "app", nil, schema); err == nil {
		t.Fatal("Effective accepted a corrupt row")
	}
	if _, err := s.Rollback(ctx, "app", nil, 4, schema, "tester"); err == nil {
		t.Fatal("Rollback accepted a corrupt row")
	}
	// A device view merges the app scope, so broken app rows block device reads and device writes
	// too: nothing may be written on top of a baseline the service could not read.
	dev := "dev"
	if _, _, _, err := s.Effective(ctx, "app", &dev, schema); err == nil {
		t.Fatal("device Effective ignored a corrupt app-level row")
	}
	if _, _, err := s.Set(ctx, "app", &dev, schema, map[string]any{"name": "ok"}, "tester", false); err == nil {
		t.Fatal("device Set wrote over an unreadable app-level baseline")
	}
	// Rollback to a specific broken version must fail on the unreadable payload, not silently copy
	// an empty object forward.
	if _, err := s.Rollback(ctx, "app", nil, 1, schema, "tester"); err == nil {
		t.Fatal("Rollback accepted a corrupt stored payload")
	}

	// A device row that is corrupt while the app scope stays clean isolates the same failure to the
	// device read: the device scope stays writable only through validated paths.
	newTestApp(t, db, "app2")
	if _, err := db.Exec(`INSERT INTO app_configs(id,app_id,device_id,version,values_json,created_by,created_at)
VALUES('dev-bad','app2','dev',1,'{oops','raw','now')`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Set(ctx, "app2", &dev, schema, map[string]any{"name": "ok"}, "tester", false); err == nil {
		t.Fatal("device Set accepted an unreadable device baseline")
	}
	if _, err := s.History(ctx, "app2", &dev); err == nil {
		t.Fatal("device History accepted a corrupt row")
	}
	if _, err := s.Rollback(ctx, "app2", &dev, 1, schema, "tester"); err == nil {
		t.Fatal("device Rollback accepted a corrupt row")
	}
	// A clean device row on a clean app is unaffected by another app's corruption.
	if _, _, err := s.Set(ctx, "app2", nil, schema, map[string]any{"name": "clean"}, "tester", false); err != nil {
		t.Fatalf("app-level Set on an unaffected app: %v", err)
	}
	if _, _, _, err := s.Effective(ctx, "app2", nil, schema); err != nil {
		t.Fatalf("app-level Effective on an unaffected app: %v", err)
	}
}

// ---------- service: storage failures propagate ----------

func TestCoverageStorageFailuresPropagate(t *testing.T) {
	db := testutil.DB(t)
	newTestApp(t, db, "app")
	newTestDevice(t, db, "dev")
	ctx := context.Background()
	down := closedDB(t)
	s := New(down, nil)
	schema := json.RawMessage(`{"type":"object","properties":{"name":{"type":"string"}},"required":["name"]}`)
	dev := "dev"

	// Every public entry point must report the storage failure instead of inventing an empty config.
	if _, _, _, err := s.Effective(ctx, "app", nil, schema); err == nil {
		t.Error("Effective swallowed the storage error")
	}
	if _, _, _, err := s.Effective(ctx, "app", &dev, schema); err == nil {
		t.Error("device Effective swallowed the storage error")
	}
	if _, _, err := s.Set(ctx, "app", nil, schema, map[string]any{"name": "x"}, "tester", false); err == nil {
		t.Error("Set swallowed the storage error")
	}
	if _, _, err := s.Set(ctx, "app", nil, schema, map[string]any{"name": "x"}, "tester", true); err == nil {
		t.Error("dry-run Set swallowed the storage error")
	}
	if _, err := s.History(ctx, "app", nil); err == nil {
		t.Error("History swallowed the storage error")
	}
	if _, err := s.Rollback(ctx, "app", nil, 1, schema, "tester"); err == nil {
		t.Error("Rollback swallowed the storage error")
	}
	if _, err := s.ForDevice(ctx, "app", dev, schema); err == nil {
		t.Error("ForDevice swallowed the storage error")
	}
	if _, err := s.nextVersion(ctx, "app"); err == nil {
		t.Error("nextVersion swallowed the storage error")
	}

	// effective(): app-level read failure, then device-level failure with a healthy app read.
	m := mustParse(t, schema)
	if _, _, err := effective(ctx, down, "app", nil, m); err == nil {
		t.Error("effective() swallowed the app-level read error")
	}
	if _, _, err := effective(ctx, failDevices{ok: db, down: down}, "app", &dev, m); err == nil {
		t.Error("effective() swallowed the device-level read error")
	}
	// Same shape through Set: the baseline read must not be ignored.
	if _, _, err := s.Set(ctx, "app", &dev, schema, map[string]any{"name": "x"}, "tester", false); err == nil {
		t.Error("device Set swallowed the storage error")
	}
	// The healthy database still reads the app scope the failing handle could not.
	if _, _, err := New(db, nil).Set(ctx, "app", nil, schema, map[string]any{"name": "x"}, "tester", false); err != nil {
		t.Fatalf("healthy Set after failures: %v", err)
	}
}

// Rollback of a version that never existed must report NOT_FOUND rather than writing an empty
// configuration forward (CFG-01: rollback is a versioned record of an earlier value).
func TestCoverageRollbackUnknownVersionReportsNotFound(t *testing.T) {
	db := testutil.DB(t)
	newTestApp(t, db, "app")
	newTestDevice(t, db, "dev")
	ctx := context.Background()
	s := New(db, nil)
	schema := json.RawMessage(`{"type":"object","properties":{"name":{"type":"string"},"token":{"type":"string","x-smush-secret":"vault"}}}`)
	dev := "dev"
	for _, d := range []*string{nil, &dev} {
		p := problemOf(t, func() error { _, err := s.Rollback(ctx, "app", d, 42, schema, "tester"); return err }())
		if p.Code != httpx.CodeNotFound {
			t.Fatalf("rollback of an unknown version = %s, want NOT_FOUND", p.Code)
		}
	}
	// The refusal must not have consumed a version.
	if n, _, err := s.Set(ctx, "app", nil, schema, map[string]any{"name": "first"}, "tester", false); err != nil || n != 1 {
		t.Fatalf("Set after a refused rollback = %d, %v", n, err)
	}
}

// A version record must contain exactly what the caller sent, and the reported diff must be the
// caller's change set: server-applied defaults belong to the read path, so changing a default in a
// later release still takes effect instead of being frozen into stored rows (CFG-01 precedence).
func TestCoverageSetStoresOnlyCallerValues(t *testing.T) {
	db := testutil.DB(t)
	newTestApp(t, db, "app")
	ctx := context.Background()
	s := New(db, nil)
	schema := json.RawMessage(`{"type":"object","properties":{
		"name":{"type":"string","default":"d"},
		"port":{"type":"integer","default":80},
		"flag":{"type":"boolean","default":false},
		"token":{"type":"string","x-smush-secret":"vault"}}}`)

	ver, diff, err := s.Set(ctx, "app", nil, schema, map[string]any{"name": "x"}, "tester", false)
	if err != nil || ver != 1 {
		t.Fatalf("Set = %d, %v", ver, err)
	}
	if len(diff) != 1 || diff[0].Path != "name" || diff[0].New != "x" {
		t.Fatalf("diff = %+v, want only the caller's name change", diff)
	}
	h, err := s.History(ctx, "app", nil)
	if err != nil || len(h) != 1 {
		t.Fatalf("history = %d, %v", len(h), err)
	}
	if !reflect.DeepEqual(h[0].Values, map[string]any{"name": "x"}) {
		t.Fatalf("stored row = %#v, want the caller's values only", h[0].Values)
	}
	// Reading applies the defaults; a secret binding stays out of the values.
	v, a, ver, err := s.Effective(ctx, "app", nil, schema)
	if err != nil || ver != 1 || len(a) != 0 ||
		!reflect.DeepEqual(v, map[string]any{"name": "x", "port": float64(80), "flag": false}) {
		t.Fatalf("effective = %#v, aliases %#v, version %d, %v", v, a, ver, err)
	}
	// Changing the default afterwards changes the effective value without touching the row.
	relaxed := json.RawMessage(`{"type":"object","properties":{"name":{"type":"string","default":"d"},"port":{"type":"integer","default":8080},"flag":{"type":"boolean","default":false}}}`)
	if v, _, _, err := s.Effective(ctx, "app", nil, relaxed); err != nil || v["port"] != float64(8080) {
		t.Fatalf("effective with a changed default = %#v, %v", v, err)
	}
	// A dry run reports the same diff shape and stores nothing. Note that a Set replaces the caller's
	// value object, so omitting a previously sent key is reported as a removal.
	n, dryDiff, err := s.Set(ctx, "app", nil, schema, map[string]any{"port": float64(443)}, "tester", true)
	if err != nil || n != 2 {
		t.Fatalf("dry run = %d, %v", n, err)
	}
	wantDiff := []Change{{"name", "x", nil}, {"port", nil, float64(443)}}
	if !reflect.DeepEqual(dryDiff, wantDiff) {
		t.Fatalf("dry-run diff = %+v, want %+v", dryDiff, wantDiff)
	}
	if hh, _ := s.History(ctx, "app", nil); len(hh) != 1 {
		t.Fatalf("dry run stored %d rows", len(hh))
	}
}

// Nested secret bindings must be addressable by their dotted path, otherwise two groups using the
// same alias key overwrite each other's binding.
func TestCoverageSecretPathIncludesPrefix(t *testing.T) {
	m := mustParse(t, json.RawMessage(`{"type":"object","properties":{
		"a":{"type":"object","properties":{"token":{"type":"string","x-smush-secret":"vault"}}},
		"b":{"type":"object","properties":{"token":{"type":"string","x-smush-secret":"vault"}}}}}`))
	values := map[string]any{
		"a":     map[string]any{"token": "alias-a"},
		"b":     map[string]any{"token": "alias-b"},
		"token": "not declared in the schema",
	}
	aliases := map[string]string{}
	separate(m, values, "", aliases)
	if !reflect.DeepEqual(aliases, map[string]string{"a.token": "alias-a", "b.token": "alias-b"}) {
		t.Fatalf("aliases = %v, want the nested paths", aliases)
	}
	if _, ok := values["token"]; !ok {
		t.Fatal("separate() removed a key the schema does not declare")
	}
	for _, g := range []string{"a", "b"} {
		if _, ok := values[g].(map[string]any)["token"]; ok {
			t.Fatalf("%s.token leaked into the effective values", g)
		}
	}
}

// ---------- service: transient write conflicts ----------

// TestCoverageSetRetriesBusyAllocation covers the retry loop in insertVersion: with a competing
// writer holding the SQLite write lock, the allocating INSERT reports SQLITE_BUSY, which must be
// retried rather than lost (M1-R-008). The service under test uses busy_timeout(0) so the busy
// condition surfaces immediately instead of blocking on the 5s default.
func TestCoverageSetRetriesBusyAllocation(t *testing.T) {
	db := testutil.DB(t)
	newTestApp(t, db, "app")
	file := dbFile(t, db)
	open := func() *sql.DB {
		h, err := sql.Open("sqlite", "file:"+file+"?_pragma=busy_timeout(0)&_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = h.Close() })
		return h
	}
	blocker, held := open(), make(chan struct{})
	writer := open()
	s := New(writer, nil)

	lock := func() *sql.Tx {
		tx, err := blocker.BeginTx(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.ExecContext(context.Background(), `UPDATE apps SET display_name='locked' WHERE id='app'`); err != nil {
			tx.Rollback()
			t.Fatal(err)
		}
		return tx
	}

	t.Run("sustained conflict is reported, never silently dropped", func(t *testing.T) {
		tx := lock()
		released := make(chan struct{})
		go func() { <-held; tx.Rollback(); close(released) }()
		_, _, err := s.Set(context.Background(), "app", nil, versionSchema, map[string]any{"name": "busy"}, "tester", false)
		close(held)
		// Wait for the blocker to roll back before the next subtest takes the lock again;
		// otherwise its lock() races this rollback and fails with SQLITE_BUSY (Linux core 0442e08).
		<-released
		// After the retries are exhausted the driver error is returned verbatim; the HTTP layer maps
		// it to INTERNAL. Nothing may be reported as success and nothing may be stored.
		if err == nil {
			t.Fatal("Set reported success while the write lock stayed held")
		}
		if !strings.Contains(strings.ToLower(err.Error()), "locked") {
			t.Errorf("Set error = %v, want the busy conflict", err)
		}
		if h, err := s.History(context.Background(), "app", nil); err != nil || len(h) != 0 {
			t.Fatalf("failed Set stored a version: %d rows, %v", len(h), err)
		}
	})

	t.Run("released conflict is retried to success", func(t *testing.T) {
		tx := lock()
		released := make(chan struct{})
		go func() {
			// 10ms, well inside insertVersion's ~108ms retry budget (24 attempts of 1-8ms) even on a
			// slow hosted runner, but long enough that the first attempt meets the held lock.
			time.Sleep(10 * time.Millisecond)
			tx.Rollback()
			close(released)
		}()
		n, _, err := s.Set(context.Background(), "app", nil, versionSchema, map[string]any{"name": "retry"}, "tester", false)
		<-released
		if err != nil {
			t.Fatalf("Set did not recover from a transient write conflict: %v", err)
		}
		if n != 1 {
			t.Fatalf("retried Set allocated version %d, want 1", n)
		}
	})

	t.Run("cancelled context stops the retry loop", func(t *testing.T) {
		tx := lock()
		defer tx.Rollback()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Millisecond)
		defer cancel()
		if _, _, err := s.Set(ctx, "app", nil, versionSchema, map[string]any{"name": "cancel"}, "tester", false); err == nil {
			t.Fatal("Set succeeded while another writer held the write lock")
		}
	})
}

// ---------- audit context of a version record ----------

func TestCoverageAuditActorAndChangedPaths(t *testing.T) {
	db := testutil.DB(t)
	newTestApp(t, db, "app")
	newTestDevice(t, db, "dev")
	ctx := context.Background()
	s := New(db, nil)
	aud := audit.New(db, nil)
	schema := json.RawMessage(`{"type":"object","properties":{"name":{"type":"string"},"token":{"type":"string","x-smush-secret":"vault"}}}`)

	// An empty actor id falls back to the authenticated actor on the context.
	adminCtx := httpx.WithActor(ctx, &httpx.Actor{Kind: httpx.ActorAdmin, ID: "admin-from-ctx", Scopes: []string{"admin"}})
	if _, _, err := s.Set(adminCtx, "app", nil, schema, map[string]any{"name": "a"}, "", false); err != nil {
		t.Fatal(err)
	}
	// A device actor is recorded as such even when the caller passes an explicit operator id.
	devCtx := httpx.WithActor(ctx, &httpx.Actor{Kind: httpx.ActorDevice, ID: "dev-9"})
	if _, _, err := s.Set(devCtx, "app", nil, schema, map[string]any{"name": "b"}, "cli-user", false); err != nil {
		t.Fatal(err)
	}
	// An anonymous context keeps the caller-supplied actor id.
	if _, _, err := s.Set(ctx, "app", nil, schema, map[string]any{"name": "c"}, "fallback-id", false); err != nil {
		t.Fatal(err)
	}

	events, _, err := aud.List(ctx, audit.Query{Target: "app", Action: "appconfig.set"})
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 3 {
		t.Fatalf("events = %d, want 3", len(events))
	}
	// The caller-supplied id wins whenever it is non-empty; the context actor only fills the gap.
	want := []struct{ kind, id string }{{"admin", "admin-from-ctx"}, {"device", "cli-user"}, {"admin", "fallback-id"}}
	for i, w := range want {
		if events[i].ActorKind != w.kind || events[i].ActorID != w.id {
			t.Errorf("event %d = %s/%s, want %s/%s", i, events[i].ActorKind, events[i].ActorID, w.kind, w.id)
		}
	}

	// recordAuditTx normalises a nil changed-path list to an empty one and records the rollback
	// target, so an audit reader never has to distinguish null from [].
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	target := 7
	if err := s.recordAuditTx(ctx, tx, "app", nil, "direct", "appconfig.direct", 3, 4, &target, nil); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	events, _, err = aud.List(ctx, audit.Query{Target: "app", Action: "appconfig.direct"})
	if err != nil || len(events) != 1 {
		t.Fatalf("direct audit event = %d, %v", len(events), err)
	}
	if cp, ok := events[0].Context["changedPaths"].([]any); !ok || len(cp) != 0 {
		t.Fatalf("changedPaths = %#v, want an empty list", events[0].Context["changedPaths"])
	}
	if events[0].Context["targetVersion"] != json.Number("7") || events[0].Context["toVersion"] != json.Number("4") {
		t.Fatalf("context = %#v", events[0].Context)
	}
	// The device slot is null (never an empty string) for app-level records.
	if dev, ok := events[0].Context["deviceId"]; !ok || dev != nil {
		t.Fatalf("deviceId = %#v", dev)
	}
}

// ---------- ForDevice envelope ----------

func TestCoverageForDeviceEnvelope(t *testing.T) {
	db := testutil.DB(t)
	newTestApp(t, db, "app")
	newTestDevice(t, db, "dev")
	ctx := context.Background()
	s := New(db, nil)
	schema := json.RawMessage(`{"type":"object","properties":{"name":{"type":"string","default":"d"},"token":{"type":"string","x-smush-secret":"vault"}}}`)
	dev := "dev"
	if _, _, err := s.Set(ctx, "app", &dev, schema, map[string]any{"name": "device", "token": "vault-a"}, "tester", false); err != nil {
		t.Fatal(err)
	}
	env, err := s.ForDevice(ctx, "app", "dev", schema)
	if err != nil {
		t.Fatal(err)
	}
	values, _ := env["values"].(map[string]any)
	aliases, _ := env["aliases"].(map[string]string)
	if values["name"] != "device" || aliases["token"] != "vault-a" || env["version"] != 1 {
		t.Fatalf("envelope = %#v", env)
	}
	if _, ok := values["token"]; ok {
		t.Fatalf("envelope leaked a secret binding into values: %#v", values)
	}
	if _, err := s.ForDevice(ctx, "app", "dev", json.RawMessage(`{"type":"string"}`)); err == nil {
		t.Fatal("ForDevice accepted an invalid schema")
	}
}

// ---------- storage failures inside the allocating transaction ----------

// A config store mounted read-only (the operator restored a snapshot, the disk is remounted ro)
// must reject writes outright instead of retrying them into the allocation loop.
func TestCoverageReadonlyStoreRejectsWrites(t *testing.T) {
	db := testutil.DB(t)
	newTestApp(t, db, "app")
	ro, err := sql.Open("sqlite", "file:"+dbFile(t, db)+"?mode=ro&_pragma=busy_timeout(0)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ro.Close() })
	s := New(ro, nil)
	ctx := context.Background()
	// Reads still work, so the dry run reports the version a write would allocate.
	if n, _, err := s.Set(ctx, "app", nil, versionSchema, map[string]any{"name": "x"}, "tester", true); err != nil || n != 1 {
		t.Fatalf("dry run on a read-only store = %d, %v", n, err)
	}
	start := time.Now()
	_, _, err = s.Set(ctx, "app", nil, versionSchema, map[string]any{"name": "x"}, "tester", false)
	if err == nil {
		t.Fatal("write accepted by a read-only store")
	}
	if strings.Contains(strings.ToLower(err.Error()), "locked") {
		t.Fatalf("read-only failure was misclassified as a conflict: %v", err)
	}
	// A permanent failure must not enter the allocation retry loop: 24 retries would add >100ms of
	// back-off sleeps before reporting the very same error.
	if d := time.Since(start); d > 60*time.Millisecond {
		t.Fatalf("read-only Set took %v, so a permanent failure was retried", d)
	}
	if _, err := s.Rollback(ctx, "app", nil, 1, versionSchema, "tester"); err == nil {
		t.Fatal("rollback accepted by a read-only store")
	}
	if h, err := s.History(ctx, "app", nil); err != nil || len(h) != 0 {
		t.Fatalf("read-only store gained rows: %d, %v", len(h), err)
	}
}

// insertVersion must stop at the first failure when the caller's context is already done, and a
// transaction that cannot even begin must not be retried.
func TestCoverageCanceledContextStopsAllocation(t *testing.T) {
	db := testutil.DB(t)
	newTestApp(t, db, "app")
	s := New(db, nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.insertVersion(ctx, "row-1", "app", nil, `{"name":"x"}`, "tester", "appconfig.set", nil, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("insertVersion with a cancelled context = %v, want context.Canceled", err)
	}
	if _, err := s.insertVersion(ctx, "row-2", "app", nil, `{"name":"x"}`, "tester", "appconfig.set", nil, []string{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("insertVersion with an explicit empty change list = %v, want context.Canceled", err)
	}
	if _, _, err := s.Set(ctx, "app", nil, versionSchema, map[string]any{"name": "x"}, "tester", false); err == nil {
		t.Fatal("Set accepted a cancelled context")
	}
	if _, err := db.Exec(`SELECT count(*) FROM app_configs`); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM app_configs`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("rows after cancelled allocation = %d (%v)", n, err)
	}
}

// The version row and its audit record are written in one transaction: if the audit log is
// unavailable the configuration change must not land (CFG-01 versioned record with diff).
func TestCoverageAuditFailureRollsBackConfigWrite(t *testing.T) {
	db := testutil.DB(t)
	newTestApp(t, db, "app")
	ctx := context.Background()
	s := New(db, nil)
	if _, _, err := s.Set(ctx, "app", nil, versionSchema, map[string]any{"name": "before"}, "tester", false); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DROP TABLE audit_events`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Set(ctx, "app", nil, versionSchema, map[string]any{"name": "after"}, "tester", false); err == nil {
		t.Fatal("Set succeeded without an audit log")
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM app_configs WHERE values_json LIKE '%after%'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("%d config rows committed without their audit record", n)
	}
	// The previously stored version is untouched and still the effective one.
	if _, _, ver, err := s.Effective(ctx, "app", nil, versionSchema); err != nil || ver != 1 {
		t.Fatalf("effective version = %d, %v", ver, err)
	}
}

// A row whose version column is not an integer (written around the service) must fail the read
// rather than surface as version 0 or a panic.
func TestCoverageHistoryRejectsUnscannableRow(t *testing.T) {
	db := testutil.DB(t)
	newTestApp(t, db, "app")
	if _, err := db.Exec(`INSERT INTO app_configs(id,app_id,device_id,version,values_json,created_by,created_at)
VALUES('bad-version','app',NULL,'not-a-number','{"name":"x"}','raw','now')`); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	s := New(db, nil)
	if _, err := s.History(ctx, "app", nil); err == nil {
		t.Fatal("History returned a row whose version is not an integer")
	}
	// latest() orders by the same column, so Effective must report the failure too.
	if _, _, _, err := s.Effective(ctx, "app", nil, versionSchema); err == nil {
		t.Fatal("Effective ignored an unreadable stored row")
	}
}

// A declared secret is an opaque reference: the server checks its shape, not that the credential
// exists, so an alias-shaped plaintext value is stored verbatim. Pinned so the boundary stays a
// deliberate contract instead of an accident (CFG-01: "store an opaque reference, not plaintext").
func TestCoverageSecretAliasIsUnverifiedReference(t *testing.T) {
	db := testutil.DB(t)
	newTestApp(t, db, "app")
	ctx := context.Background()
	s := New(db, nil)
	schema := json.RawMessage(`{"type":"object","properties":{"token":{"type":"string","x-smush-secret":"vault"}}}`)
	if _, _, err := s.Set(ctx, "app", nil, schema, map[string]any{"token": "hunter2"}, "tester", false); err != nil {
		t.Fatalf("alias-shaped value rejected: %v", err)
	}
	v, a, _, err := s.Effective(ctx, "app", nil, schema)
	if err != nil || a["token"] != "hunter2" {
		t.Fatalf("envelope = %v, %v, %v", v, a, err)
	}
	if _, ok := v["token"]; ok {
		t.Fatalf("secret binding leaked into values: %v", v)
	}
	// Anything that is not alias-shaped (spaces, uppercase, punctuation, length) is refused, which
	// is the only defence left against storing a raw credential in a config field.
	for _, bad := range []string{"hunter2 s3cr3t", "Hunter2", "hunter.2!", " hunter2", "hunter2 ", strings.Repeat("a", 65), "vault/../other"} {
		if _, _, err := s.Set(ctx, "app", nil, schema, map[string]any{"token": bad}, "tester", false); err == nil {
			t.Errorf("raw credential shape %q accepted as an alias", bad)
		}
	}
}

// ---------- HTTP surface ----------

func TestCoverageRoutes(t *testing.T) {
	db := testutil.DB(t)
	newTestApp(t, db, "app")
	newTestDevice(t, db, "dev")
	ctx := context.Background()
	s := New(db, nil)
	schema := json.RawMessage(`{"type":"object","properties":{"name":{"type":"string","default":"d"},"token":{"type":"string","x-smush-secret":"vault"},"port":{"type":"integer","minimum":1,"maximum":10}},"required":["name"]}`)
	lookupErr := errors.New("manifest gone")
	lookup := func(_ context.Context, app string) (json.RawMessage, error) {
		if app == "missing" {
			return nil, httpx.Errorf(httpx.CodeNotFound, "app not found")
		}
		if app == "broken" {
			return nil, lookupErr
		}
		return schema, nil
	}
	// "rotten" has a valid manifest and an unreadable stored row: the routes must surface the read
	// failure instead of answering with an empty configuration.
	newTestApp(t, db, "rotten")
	if _, err := db.Exec(`INSERT INTO app_configs(id,app_id,device_id,version,values_json,created_by,created_at)
VALUES('rotten-1','rotten',NULL,1,'{broken','raw','now')`); err != nil {
		t.Fatal(err)
	}
	byKey := map[string]httpx.Route{}
	for _, r := range Routes(s, lookup) {
		byKey[r.Method+" "+r.Pattern] = r
		if r.Auth != httpx.AuthAdmin || r.Scope != "dev" {
			t.Errorf("route %s %s: auth=%v scope=%q, must be admin-scoped", r.Method, r.Pattern, r.Auth, r.Scope)
		}
	}
	wants := []string{
		"GET /apps/{id}/config/schema",
		"GET /apps/{id}/config",
		"POST /apps/{id}/config",
		"GET /apps/{id}/config/history",
		"POST /apps/{id}/config/rollback",
	}
	if len(byKey) != len(wants) {
		t.Fatalf("routes = %d, want %d", len(byKey), len(wants))
	}
	for _, k := range wants {
		if _, ok := byKey[k]; !ok {
			t.Fatalf("missing route %s", k)
		}
	}

	call := func(key, app, target, body string, actor *httpx.Actor) (int, string, error) {
		t.Helper()
		req := httptest.NewRequest(strings.SplitN(key, " ", 2)[0], target, strings.NewReader(body))
		req.SetPathValue("id", app)
		if actor != nil {
			req = req.WithContext(httpx.WithActor(req.Context(), actor))
		}
		rec := httptest.NewRecorder()
		err := byKey[key].Handler(rec, req)
		return rec.Code, rec.Body.String(), err
	}
	admin := &httpx.Actor{Kind: httpx.ActorAdmin, ID: "adm", Scopes: []string{"dev"}}

	t.Run("scoped tokens cannot reach other apps", func(t *testing.T) {
		scoped := &httpx.Actor{Kind: httpx.ActorAdmin, ID: "cli", Scopes: []string{"dev"}, AppIDs: []string{"other"}}
		for _, key := range wants {
			_, _, err := call(key, "app", strings.SplitN(key, " ", 2)[1], `{"values":{},"version":1}`, scoped)
			if problemOf(t, err).Code != httpx.CodeForbidden {
				t.Errorf("%s: scoped token was not refused", key)
			}
		}
		// The same token may touch its own app, and an unscoped actor reaches the handler where
		// authentication (not authorisation) is the router's job.
		if _, _, err := call("GET /apps/{id}/config", "other", "/apps/other/config", "", scoped); err != nil {
			t.Errorf("own app denied: %v", err)
		}
		if _, _, err := call("GET /apps/{id}/config", "app", "/apps/app/config", "", nil); err != nil {
			t.Errorf("anonymous actor rejected by the handler: %v", err)
		}
	})

	t.Run("lookup errors propagate", func(t *testing.T) {
		_, _, err := call("GET /apps/{id}/config/schema", "missing", "/apps/missing/config/schema", "", admin)
		if problemOf(t, err).Code != httpx.CodeNotFound {
			t.Errorf("missing app: %v", err)
		}
		_, _, err = call("GET /apps/{id}/config", "broken", "/apps/broken/config", "", admin)
		if err == nil || !errors.Is(err, lookupErr) {
			t.Errorf("lookup error: %v", err)
		}
	})

	t.Run("schema echoes the manifest schema", func(t *testing.T) {
		code, body, err := call("GET /apps/{id}/config/schema", "app", "/apps/app/config/schema", "", admin)
		if err != nil || code != 200 || !strings.Contains(body, `"x-smush-secret"`) {
			t.Fatalf("schema route: %d %q %v", code, body, err)
		}
	})

	t.Run("get applies defaults", func(t *testing.T) {
		_, body, err := call("GET /apps/{id}/config", "app", "/apps/app/config", "", admin)
		if err != nil {
			t.Fatal(err)
		}
		var env struct {
			Values  map[string]any    `json:"values"`
			Aliases map[string]string `json:"aliases"`
			Version int               `json:"version"`
		}
		if e := json.Unmarshal([]byte(body), &env); e != nil {
			t.Fatal(e)
		}
		if env.Version != 0 || env.Values["name"] != "d" || len(env.Aliases) != 0 {
			t.Fatalf("empty config envelope: %s", body)
		}
	})

	t.Run("set validates the body", func(t *testing.T) {
		bad := []struct{ name, body string }{
			{"empty body", ``},
			{"not json", `nope`},
			{"array body", `["name"]`},
			{"unknown field", `{"values":{"name":"a"},"force":true}`},
			{"trailing data", `{"values":{"name":"a"}} {}`},
			{"values null", `{"values":null}`},
			{"wrong scalar", `{"values":{"name":7}}`},
			{"unknown property", `{"values":{"name":"a","admin":true}}`},
			{"out of range", `{"values":{"name":"a","port":99}}`},
			{"plaintext secret", `{"values":{"name":"a","token":"hunter2 s3cr3t"}}`},
		}
		for _, c := range bad {
			_, _, err := call("POST /apps/{id}/config", "app", "/apps/app/config", c.body, admin)
			if problemOf(t, err).Code != httpx.CodeInvalidArgument {
				t.Errorf("%s: %v", c.name, err)
			}
		}
		_, body, err := call("POST /apps/{id}/config", "app", "/apps/app/config?dryRun=1", `{"values":{"name":"a","port":8}}`, admin)
		if err != nil {
			t.Fatal(err)
		}
		var dry struct {
			Version int      `json:"version"`
			Diff    []Change `json:"diff"`
		}
		if e := json.Unmarshal([]byte(body), &dry); e != nil || dry.Version != 1 || len(dry.Diff) != 2 {
			t.Fatalf("dry run = %s %v", body, e)
		}
		if h, _ := s.History(ctx, "app", nil); len(h) != 0 {
			t.Fatal("dry run persisted a version")
		}
		_, body, err = call("POST /apps/{id}/config", "app", "/apps/app/config", `{"values":{"name":"a","port":8,"token":"vault-a"}}`, admin)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(body, `"version":1`) {
			t.Fatalf("set = %s", body)
		}
	})

	t.Run("device scope is read back", func(t *testing.T) {
		if _, _, err := call("POST /apps/{id}/config", "app", "/apps/app/config?deviceId=dev", `{"values":{"name":"dev"}}`, admin); err != nil {
			t.Fatal(err)
		}
		_, body, err := call("GET /apps/{id}/config", "app", "/apps/app/config?deviceId=dev", "", admin)
		if err != nil {
			t.Fatal(err)
		}
		var env struct {
			Values map[string]any `json:"values"`
		}
		if e := json.Unmarshal([]byte(body), &env); e != nil || env.Values["name"] != "dev" {
			t.Fatalf("device config = %s %v", body, e)
		}
		// The app scope is unaffected by the device override.
		_, body, err = call("GET /apps/{id}/config", "app", "/apps/app/config", "", admin)
		if err != nil || !strings.Contains(body, `"name":"a"`) {
			t.Fatalf("app config = %s %v", body, err)
		}
	})

	t.Run("unreadable stored config is reported", func(t *testing.T) {
		if _, _, err := call("GET /apps/{id}/config", "rotten", "/apps/rotten/config", "", admin); err == nil {
			t.Error("GET config hid a corrupt stored row")
		}
		if _, _, err := call("GET /apps/{id}/config/history", "rotten", "/apps/rotten/config/history", "", admin); err == nil {
			t.Error("GET history hid a corrupt stored row")
		}
		if _, _, err := call("POST /apps/{id}/config", "rotten", "/apps/rotten/config", `{"values":{"name":"a"}}`, admin); err == nil {
			t.Error("POST config wrote over an unreadable baseline")
		}
	})

	t.Run("history and rollback", func(t *testing.T) {
		_, body, err := call("GET /apps/{id}/config/history", "app", "/apps/app/config/history", "", admin)
		if err != nil || !strings.Contains(body, `"items"`) || !strings.Contains(body, `"version":1`) {
			t.Fatalf("history = %s %v", body, err)
		}
		if _, _, err := call("POST /apps/{id}/config/rollback", "app", "/apps/app/config/rollback", ``, admin); err == nil {
			t.Error("empty rollback body accepted")
		}
		if _, _, err := call("POST /apps/{id}/config/rollback", "app", "/apps/app/config/rollback", `{"version":99}`, admin); problemOf(t, err).Code != httpx.CodeNotFound {
			t.Error("unknown rollback target did not report NOT_FOUND")
		}
		_, body, err = call("POST /apps/{id}/config/rollback", "app", "/apps/app/config/rollback", `{"version":1}`, admin)
		if err != nil || !strings.Contains(body, `"version":3`) {
			t.Fatalf("rollback = %s %v", body, err)
		}
	})
}

// ---------- untouched helpers keep their contract ----------

func TestCoverageMergeAndChangeHelpers(t *testing.T) {
	dst := map[string]any{"a": map[string]any{"x": 1, "keep": 2}, "b": 1}
	merge(dst, map[string]any{"a": map[string]any{"x": 9}, "b": map[string]any{"y": 2}})
	if !reflect.DeepEqual(dst, map[string]any{"a": map[string]any{"x": 9, "keep": 2}, "b": map[string]any{"y": 2}}) {
		t.Fatalf("merge = %#v", dst)
	}
	// changes() reports the caller's values, not the merged view, and sorts by path.
	got := changes(map[string]any{"keep": 1, "gone": 1}, map[string]any{"keep": 1, "new": 2, "z": 3, "a": 4})
	want := []Change{{"a", nil, 4}, {"gone", 1, nil}, {"new", nil, 2}, {"z", nil, 3}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("changes = %#v, want %#v", got, want)
	}
	// changedKeyPaths walks nested maps, so a nested edit is auditable at its leaf path.
	devPaths := changedKeyPaths(
		map[string]any{"n": map[string]any{"a": 1, "b": 2}, "same": 1},
		map[string]any{"n": map[string]any{"a": 1, "b": 3}, "same": 1, "added": 1},
	)
	if !reflect.DeepEqual(devPaths, []string{"added", "n.b"}) {
		t.Fatalf("changedKeyPaths = %v", devPaths)
	}
	if got := changedKeyPaths(map[string]any{"n": map[string]any{}}, map[string]any{"n": map[string]any{"a": 1}}); !reflect.DeepEqual(got, []string{"n.a"}) {
		t.Fatalf("added nested group = %v", got)
	}
}
