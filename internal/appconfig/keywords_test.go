package appconfig

// Schema-keyword parity tests for `propertyNames` and `not` (SDK-01, CFG-01).
//
// The TypeScript protocol validator (packages/protocol/src/schema.ts) enforces both keywords and
// the canonical capability registry schemas use them: protocol/capabilities/db.json declares
// `propertyNames: {type: string, pattern: "^[a-z][A-Za-z0-9_]{0,63}$"}` for db.insert records,
// navigation.json `propertyNames: {type: string, maxLength: 64}` for navigation.push params, and
// files.json `not: {pattern: "\\.\\."}` for files.* paths. These cases pin the control-plane
// verdicts for the same two keywords in the per-install config subset, which the Android
// (`ConfigSchema`) and Apple (`ReleaseCache.configValue`) hosts mirror; the vectors in
// `clients/android/core/src/test/resources/config-schema-vectors.json` carry the same schema and
// value pairs to those two suites.

import (
	"encoding/json"
	"errors"
	"os"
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
		t.Skipf("%s is not present in this checkout", path)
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
