package appconfig

// Schema-keyword parity tests for `propertyNames` and `not` (SDK-01, CFG-01).
//
// The TypeScript protocol validator (packages/protocol/src/schema.ts) enforces both keywords and
// the canonical capability registry schemas use them: protocol/capabilities/db.json declares
// `propertyNames: {type: string, pattern: "^[a-z][A-Za-z0-9_]{0,63}$"}` for db.insert records,
// navigation.json `propertyNames: {type: string, maxLength: 64}` for navigation.push params, and
// files.json `not: {pattern: "\\.\\."}` for files.* paths. These cases pin the control-plane
// verdicts for the same two keywords in the per-install config subset, which the host validators
// mirror: Android's `ConfigSchema` (read by `ConfigSchemaTest`) and Apple's `ReleaseCache.configValues`
// / `ReleaseCache.configSchemaSupported` (read by `ConfigCacheTests`). The schema and value pairs are
// shared as one byte-identical file, `clients/android/core/src/test/resources/config-schema-vectors.json`
// and its Apple copy under `SmushCoreTests/Resources`, so all three suites run the same vectors; the
// copy test below pins that they have not drifted apart.

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// longKey65 is exactly one character over the maxLength 64 that navigation.json puts on
// navigation.push params keys.
var longKey65 = strings.Repeat("k", 65)

// dbInsertRecordSchema is the `db.insert` `record` object from protocol/capabilities/db.json
// spelled with the keywords this subset accepts. The registry states the field-name rule as a
// `pattern`, which no config-subset validator supports (see TestSchemaKeywordsParseRejections), so
// the same "a field name never contains a space" contract is stated here as an enum of the field
// names the record may carry.
const dbInsertRecordSchema = `{"type":"object","properties":{"record":{"type":"object","properties":{` +
	`"name":{"type":"string"},"count":{"type":"integer"},"BAD NAME":{"type":"string"}}` +
	`,"propertyNames":{"type":"string","enum":["name","count"]}}}}`

func validateJSON(t *testing.T, schema, values string) []string {
	t.Helper()
	var v map[string]any
	if err := json.Unmarshal([]byte(values), &v); err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range Validate(json.RawMessage(schema), v) {
		out = append(out, e.Path+": "+e.Message)
	}
	return out
}

func TestSchemaKeywordsFieldErrors(t *testing.T) {
	cases := []struct {
		name, schema, values string
		want                 []string
	}{
		{
			"db.insert record field name with a space is rejected",
			dbInsertRecordSchema, `{"record":{"BAD NAME":"x"}}`,
			[]string{`$.record.BAD NAME: property name "BAD NAME": must match an enum value`},
		},
		{
			"db.insert record with declared field names validates",
			dbInsertRecordSchema, `{"record":{"name":"a","count":1}}`, nil,
		},
		{
			"navigation.push params key over maxLength 64 is rejected",
			`{"type":"object","properties":{"params":{"type":"object","propertyNames":{"type":"string","maxLength":64},"properties":{"` + longKey65 + `":{"type":"string"}}}}}`,
			`{"params":{"` + longKey65 + `":"v"}}`,
			[]string{`$.params.` + longKey65 + `: property name "` + longKey65 + `": is too long`},
		},
		{
			"jsonValue object key within maxLength 256 validates",
			`{"type":"object","properties":{"value":{"type":"object","propertyNames":{"type":"string","maxLength":256},"properties":{"` + longKey65 + `":{"type":"string"}}}}}`,
			`{"value":{"` + longKey65 + `":"v"}}`, nil,
		},
		{
			// files.json states the traversal rule as `not: {pattern: "\\.\\."}`; an enum is the
			// closest in-subset spelling, so the traversal token itself is what gets refused here.
			"files path matching its not-schema is rejected",
			`{"type":"object","properties":{"path":{"type":"string","not":{"type":"string","enum":[".."]}}}}`,
			`{"path":".."}`,
			[]string{"$.path: matches a schema it must not match (not)"},
		},
		{
			"files path not matching its not-schema validates",
			`{"type":"object","properties":{"path":{"type":"string","not":{"type":"string","enum":[".."]}}}}`,
			`{"path":"notes/a.md"}`, nil,
		},
		{
			"not on an object shape refuses the forbidden combination",
			`{"type":"object","properties":{"group":{"type":"object","properties":{"host":{"type":"string"},"token":{"type":"string"}},"not":{"type":"object","properties":{"host":{"type":"string"},"token":{"type":"string"}},"required":["token"]}}}}`,
			`{"group":{"host":"h","token":"t"}}`,
			[]string{"$.group: matches a schema it must not match (not)"},
		},
		{
			"not on an object shape allows every other combination",
			`{"type":"object","properties":{"group":{"type":"object","properties":{"host":{"type":"string"},"token":{"type":"string"}},"not":{"type":"object","properties":{"host":{"type":"string"},"token":{"type":"string"}},"required":["token"]}}}}`,
			`{"group":{"host":"h"}}`, nil,
		},
		{
			"propertyNames and not on one object both report, sorted by path",
			`{"type":"object","properties":{"fields":{"type":"object","properties":{"a":{"type":"string"},"BAD NAME":{"type":"string"}},"propertyNames":{"type":"string","enum":["a"]},"not":{"type":"object","properties":{"a":{"type":"string"},"BAD NAME":{"type":"string"}},"required":["BAD NAME"]}}}}`,
			`{"fields":{"BAD NAME":"x"}}`,
			[]string{
				"$.fields: matches a schema it must not match (not)",
				`$.fields.BAD NAME: property name "BAD NAME": must match an enum value`,
			},
		},
		{
			"propertyNames on a scalar schema constrains nothing",
			`{"type":"object","properties":{"s":{"type":"string","propertyNames":{"type":"string","maxLength":1}}}}`,
			`{"s":"abc"}`, nil,
		},
		{
			"keys are validated in sorted order",
			`{"type":"object","propertyNames":{"type":"string","maxLength":3},"properties":{"WXYZ":{"type":"string"},"BAD NAME":{"type":"string"},"AB":{"type":"string"}}}`,
			`{"WXYZ":"x","BAD NAME":"y","AB":"z"}`,
			[]string{
				`$.BAD NAME: property name "BAD NAME": is too long`,
				`$.WXYZ: property name "WXYZ": is too long`,
			},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := validateJSON(t, c.schema, c.values); !reflect.DeepEqual(got, c.want) {
				t.Fatalf("errors = %v, want %v", got, c.want)
			}
		})
	}
}

// A `default` must satisfy the same keywords as any other value.
func TestSchemaKeywordsDefaultIsChecked(t *testing.T) {
	schema := `{"type":"object","properties":{"record":{"type":"object","properties":{"name":{"type":"string"},"BAD NAME":{"type":"string"}},"propertyNames":{"type":"string","enum":["name"]},"default":{"BAD NAME":"x"}}}}`
	err := ValidateSchema(json.RawMessage(schema))
	if err == nil || !strings.Contains(err.Error(), "invalid default at $.record") {
		t.Fatalf("ValidateSchema = %v, want an invalid default at $.record", err)
	}
	if got := validateJSON(t, schema, `{}`); len(got) != 1 || !strings.HasPrefix(got[0], "$: ") || !strings.Contains(got[0], "invalid default") {
		t.Fatalf("Validate on the rejected schema = %v, want one error at $ naming the bad default", got)
	}
}

// TestSchemaKeywordsParseRejections pins that a malformed or out-of-subset subschema under
// `propertyNames` / `not` rejects the whole schema, so no host can be handed a shape that the
// control plane would enforce more weakly than it reads.
func TestSchemaKeywordsParseRejections(t *testing.T) {
	rejected := []struct{ name, schema, want string }{
		{"propertyNames not an object", `{"type":"object","propertyNames":"name"}`, "invalid propertyNames at $"},
		{"propertyNames null", `{"type":"object","propertyNames":null}`, "invalid propertyNames at $"},
		{"propertyNames without type", `{"type":"object","propertyNames":{"maxLength":64}}`, "invalid type at $.propertyNames"},
		{
			"propertyNames with the registry pattern keyword",
			`{"type":"object","propertyNames":{"type":"string","pattern":"^[a-z][A-Za-z0-9_]{0,63}$"}}`,
			"unsupported schema keyword pattern at $.propertyNames",
		},
		{"not not an object", `{"type":"object","not":true}`, "invalid not at $"},
		{
			// Exactly the `not` subschema files.json uses for files.* paths: no `type`, so it is
			// outside this subset and the schema is refused rather than half-enforced.
			"files.json style not is unsupported",
			`{"type":"object","properties":{"path":{"type":"string","not":{"pattern":"\\.\\."}}}}`,
			"unsupported schema keyword pattern at $.path.not",
		},
		{
			"not with the registry pattern keyword",
			`{"type":"object","properties":{"path":{"type":"string","not":{"type":"string","pattern":"\\.\\."}}}}`,
			"unsupported schema keyword pattern at $.path.not",
		},
	}
	for _, c := range rejected {
		t.Run(c.name, func(t *testing.T) {
			err := ValidateSchema(json.RawMessage(c.schema))
			if err == nil {
				t.Fatalf("ValidateSchema accepted %s", c.schema)
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error = %q, want substring %q", err.Error(), c.want)
			}
			if d, e := Defaults(json.RawMessage(c.schema)); e == nil || d != nil {
				t.Fatalf("Defaults accepted a rejected schema: %v, %v", d, e)
			}
			got := Validate(json.RawMessage(c.schema), map[string]any{})
			if len(got) != 1 || got[0].Path != "$" {
				t.Fatalf("Validate on a rejected schema = %+v, want one error at $", got)
			}
		})
	}
}

// repoFile reads [rel] from the repository root, wherever the test binary was run from, so a path
// pinned here does not depend on the package directory depth. A missing file is a product change, not
// a foreign checkout, so it fails: the only skip is for a working directory with no `go.mod` above it,
// where the repository root is genuinely unknown (RR35-005).
func repoFile(t *testing.T, rel string) []byte {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if st, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil && !st.IsDir() {
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Skipf("no go.mod above the test's working directory; %s is not reachable", rel)
		}
		dir = parent
	}
	b, err := os.ReadFile(filepath.Join(dir, rel))
	if errors.Is(err, os.ErrNotExist) {
		t.Fatalf("%s is missing from this checkout: it is a tracked file and part of the shared "+
			"config-schema contract, so deleting it breaks that contract instead of the test (RR35-005)", rel)
	}
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// androidVectorsPath and appleVectorsPath are the two copies of the shared host vector file: the
// Android one is a test resource of `:core`, the Apple one is a test resource of `SmushCoreTests`
// (copied into the bundle by `.copy("Resources")` in `Package.swift`).
const (
	androidVectorsPath = "clients/android/core/src/test/resources/config-schema-vectors.json"
	appleVectorsPath   = "clients/apple/Packages/SmushCore/Tests/SmushCoreTests/Resources/config-schema-vectors.json"
)

// TestSharedConfigSchemaVectorsCopiesAreIdentical keeps the "one vector file, three hosts" claim
// honest on the host side: `ConfigSchemaTest` reads the Android copy and `ConfigCacheTests` reads
// the Apple copy, so if those two bytes ever differ the two hosts are no longer running the same
// contract even though both suites are green. A check that the file agrees with itself (the test
// below) cannot see that.
func TestSharedConfigSchemaVectorsCopiesAreIdentical(t *testing.T) {
	want := repoFile(t, androidVectorsPath)
	got := repoFile(t, appleVectorsPath)
	if bytes.Equal(want, got) {
		return
	}
	n := len(got)
	if len(want) < n {
		n = len(want)
	}
	for i := 0; i < n; i++ {
		if want[i] != got[i] {
			t.Fatalf("%s and %s differ at byte %d (Android %.40q, Apple %.40q); re-copy the Android file over the Apple one",
				androidVectorsPath, appleVectorsPath, i, want[i:min(i+40, len(want))], got[i:min(i+40, len(got))])
		}
	}
	t.Fatalf("%s (%d bytes) and %s (%d bytes) differ only in length; re-copy the Android file over the Apple one",
		androidVectorsPath, len(want), appleVectorsPath, len(got))
}

// RR34-003: `check` and `validate` stop at the same 64 nodes both hosts allow (`MAX_NESTING` in
// `ConfigSchema.kt`, the depth guard in `ReleaseCache.swift`), so a schema neither host can
// evaluate can never be stored and synced. The bound is checked through every recursion `check`
// has — `properties` was already unbounded, `propertyNames` and `not` are the ones the new keyword
// support added — because one keyword alone would leave the other two open.
func TestSchemaKeywordsDepthBoundMatchesHosts(t *testing.T) {
	wrappers := map[string]func(string) string{
		"not":           func(s string) string { return `{"type":"string","not":` + s + `}` },
		"propertyNames": func(s string) string { return `{"type":"object","propertyNames":` + s + `}` },
		"properties":    func(s string) string { return `{"type":"object","properties":{"a":` + s + `}}` },
	}
	// deep puts a string leaf at exactly `depth` nodes: an object root, `depth-2` keyword wrappers
	// of [keyword], and the leaf. So depth 64 is the last schema the hosts accept.
	deep := func(keyword string, depth int) string {
		wrap, ok := wrappers[keyword]
		if !ok {
			t.Fatalf("no wrapper for %s", keyword)
		}
		s := `{"type":"string"}`
		for i := 2; i < depth; i++ {
			s = wrap(s)
		}
		return `{"type":"object","properties":{"c":` + s + `}}`
	}
	for keyword := range wrappers {
		if e := ValidateSchema(json.RawMessage(deep(keyword, maxSchemaDepth))); e != nil {
			t.Errorf("%s chain of %d nodes refused: %v", keyword, maxSchemaDepth, e)
		}
		for _, depth := range []int{maxSchemaDepth + 1, maxSchemaDepth + 36, 5000} {
			schema := deep(keyword, depth)
			err := ValidateSchema(json.RawMessage(schema))
			if err == nil {
				t.Fatalf("%s chain of %d nodes accepted; the hosts refuse it at %d", keyword, depth, maxSchemaDepth)
			}
			if !strings.Contains(err.Error(), "nested deeper than 64") {
				t.Fatalf("%s chain of %d nodes = %q, want the depth message", keyword, depth, err)
			}
			if d, e := Defaults(json.RawMessage(schema)); e == nil || d != nil {
				t.Fatalf("Defaults accepted a %d-node %s chain: %v, %v", depth, keyword, d, e)
			}
			if got := Validate(json.RawMessage(schema), map[string]any{}); len(got) != 1 || got[0].Path != "$" {
				t.Fatalf("Validate on a %d-node %s chain = %+v, want one error at $", depth, keyword, got)
			}
		}
	}
}

// TestSharedConfigSchemaVectorsAgreeWithControlPlane closes the loop the host suites rely on:
// `clients/android/core/src/test/resources/config-schema-vectors.json` is the shared vector list
// that Android's `ConfigSchemaTest` and the Apple `ConfigCacheTests` mirror, and every entry
// claims to carry this package's own verdict. Checking that claim here means a keyword change in
// `schema.go` (such as the `propertyNames` / `not` support added for the protocol validator parity
// work) fails the control-plane suite instead of silently leaving the hosts behind.
func TestSharedConfigSchemaVectorsAgreeWithControlPlane(t *testing.T) {
	path := "../../clients/android/core/src/test/resources/config-schema-vectors.json"
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		// Same policy as repoFile above: the file is tracked and is the contract the host suites read,
		// so its absence fails the suite rather than skipping it (RR35-005).
		t.Fatalf("%s is missing from this checkout: deleting the shared vector list breaks the "+
			"three-platform config-schema contract, not this test", path)
	}
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Cases []struct {
			Name   string          `json:"name"`
			Valid  bool            `json:"valid"`
			Schema json.RawMessage `json:"schema"`
			Values json.RawMessage `json:"values"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	if len(doc.Cases) == 0 {
		t.Fatal("the shared vector list holds no cases")
	}
	// The keyword pairs must be represented there, or this file's own tests prove nothing shared.
	seen := map[string]int{"propertyNames": 0, "not": 0}
	for _, c := range doc.Cases {
		var v map[string]any
		if err := json.Unmarshal(c.Values, &v); err != nil {
			t.Fatalf("%s: values: %v", c.Name, err)
		}
		if got := len(Validate(c.Schema, v)) == 0; got != c.Valid {
			t.Errorf("%s: control plane says valid=%v, the vector says %v", c.Name, got, c.Valid)
		}
		for _, keyword := range []string{"propertyNames", "not"} {
			if strings.Contains(string(c.Schema), `"`+keyword+`"`) {
				seen[keyword]++
			}
		}
	}
	for keyword, n := range seen {
		if n == 0 {
			t.Errorf("no vector exercises %s", keyword)
		}
	}
}
