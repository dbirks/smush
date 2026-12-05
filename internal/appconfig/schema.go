package appconfig

import (
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/dbirks/smush/internal/httpx"
)

type FieldError struct {
	Path    string `json:"path"`
	Message string `json:"message"`
}

var aliasRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,63}$`)

// maxSchemaDepth bounds `check` and `validate` recursion. Both hosts cap the same nesting at 64
// (`MAX_NESTING` in `ConfigSchema.kt`, the depth guard in `ReleaseCache.swift`), so the control
// plane must refuse what a host would refuse: without this bound the server accepted and synced a
// schema deeper than either host would evaluate, which is the silent stale-config divergence
// `ConfigSchemaTest.pathologicallyDeepSchemaIsRefused` guards against on its side (RR34-003).
// `encoding/json`'s own nesting limit is far higher (10 000) and reports it as a parse failure, so
// it is not the bound.
const maxSchemaDepth = 64

func parse(schema json.RawMessage) (map[string]any, error) {
	var m map[string]any
	if json.Unmarshal(schema, &m) != nil || m == nil {
		return nil, httpx.Errorf(httpx.CodeInvalidArgument, "schema must be a JSON object")
	}
	if e := check(m, "$", 1); e != nil {
		return nil, e
	}
	if m["type"] != "object" {
		return nil, httpx.Errorf(httpx.CodeInvalidArgument, "root schema must be object")
	}
	return m, nil
}

// check validates one node of a config schema. `depth` counts nodes from the root (the root is
// depth 1), so the same 64-node limit both hosts apply rejects `m` before any recursion continues.
func check(m map[string]any, path string, depth int) error {
	if depth > maxSchemaDepth {
		return httpx.Errorf(httpx.CodeInvalidArgument, "schema nested deeper than %d at %s", maxSchemaDepth, path)
	}
	allowed := map[string]bool{"type": true, "properties": true, "required": true, "default": true, "enum": true, "minLength": true, "maxLength": true, "minimum": true, "maximum": true, "x-smush-secret": true, "propertyNames": true, "not": true}
	for k := range m {
		if !allowed[k] {
			return httpx.Errorf(httpx.CodeInvalidArgument, "unsupported schema keyword %s at %s", k, path)
		}
	}
	t, ok := m["type"].(string)
	if !ok || (t != "object" && t != "string" && t != "number" && t != "integer" && t != "boolean") {
		return httpx.Errorf(httpx.CodeInvalidArgument, "invalid type at %s", path)
	}
	if v, ok := m["x-smush-secret"]; ok {
		s, ok := v.(string)
		if t != "string" || !ok || !aliasRE.MatchString(s) {
			return httpx.Errorf(httpx.CodeInvalidArgument, "invalid secret annotation at %s", path)
		}
	}
	for _, k := range []string{"minimum", "maximum", "minLength", "maxLength"} {
		if v, ok := m[k]; ok {
			n, yes := v.(float64)
			if !yes || ((k == "minLength" || k == "maxLength") && (t != "string" || n < 0 || n != math.Trunc(n))) || ((k == "minimum" || k == "maximum") && t != "number" && t != "integer") {
				return httpx.Errorf(httpx.CodeInvalidArgument, "invalid %s at %s", k, path)
			}
		}
	}
	if a, ok := m["enum"]; ok {
		v, yes := a.([]any)
		if !yes || len(v) == 0 {
			return httpx.Errorf(httpx.CodeInvalidArgument, "invalid enum at %s", path)
		}
	}
	// `propertyNames` and `not` each carry one subschema, which must itself be inside this
	// subset. A `not: {"pattern": ".."}` subschema (the shape protocol/capabilities/files.json
	// uses) has no `type`, so `check` still rejects it and the whole schema stays unsupported.
	for _, keyword := range []string{"propertyNames", "not"} {
		if v, exists := m[keyword]; exists {
			child, ok := v.(map[string]any)
			if !ok {
				return httpx.Errorf(httpx.CodeInvalidArgument, "invalid %s at %s", keyword, path)
			}
			if e := check(child, path+"."+keyword, depth+1); e != nil {
				return e
			}
		}
	}
	if t == "object" {
		props := map[string]any{}
		if v, exists := m["properties"]; exists {
			var ok bool
			props, ok = v.(map[string]any)
			if !ok {
				return httpx.Errorf(httpx.CodeInvalidArgument, "invalid properties at %s", path)
			}
		}
		for k, v := range props {
			child, ok := v.(map[string]any)
			if !ok {
				return httpx.Errorf(httpx.CodeInvalidArgument, "invalid property %s", k)
			}
			if e := check(child, path+"."+k, depth+1); e != nil {
				return e
			}
		}
		if v, exists := m["required"]; exists {
			a, ok := v.([]any)
			if !ok {
				return httpx.Errorf(httpx.CodeInvalidArgument, "invalid required at %s", path)
			}
			for _, x := range a {
				s, ok := x.(string)
				if !ok || props[s] == nil {
					return httpx.Errorf(httpx.CodeInvalidArgument, "invalid required property at %s", path)
				}
			}
		}
	} else if m["properties"] != nil || m["required"] != nil {
		return httpx.Errorf(httpx.CodeInvalidArgument, "object keywords on non-object at %s", path)
	}
	if v, ok := m["default"]; ok {
		var errs []FieldError
		// The node schema is one level up, so its `default` is validated one level down — matching
		// `checkSchema` handing `valid` `depth + 1` in `ConfigSchema.kt`.
		validateDepth(m, v, path, &errs, depth+1)
		if len(errs) > 0 {
			return httpx.Errorf(httpx.CodeInvalidArgument, "invalid default at %s: %s", path, errs[0].Message)
		}
	}
	return nil
}
func ValidateSchema(schema json.RawMessage) error { _, e := parse(schema); return e }
func defaults(m map[string]any) map[string]any {
	out := map[string]any{}
	props, _ := m["properties"].(map[string]any)
	for k, v := range props {
		child := v.(map[string]any)
		if d, ok := child["default"]; ok {
			out[k] = clone(d)
		} else if child["type"] == "object" {
			nested := defaults(child)
			if len(nested) > 0 {
				out[k] = nested
			}
		}
	}
	return out
}
func Defaults(schema json.RawMessage) (map[string]any, error) {
	m, e := parse(schema)
	if e != nil {
		return nil, e
	}
	return defaults(m), nil
}
func clone(v any) any { b, _ := json.Marshal(v); var out any; _ = json.Unmarshal(b, &out); return out }
func validate(m map[string]any, v any, path string, errs *[]FieldError) {
	validateDepth(m, v, path, errs, 1)
}

// validateDepth is `validate` with the depth counter `check` shares with it: a `default` sits one
// level below the schema that declares it, and both recursions stop at `maxSchemaDepth`.
func validateDepth(m map[string]any, v any, path string, errs *[]FieldError, depth int) {
	add := func(s string) { *errs = append(*errs, FieldError{path, s}) }
	if depth > maxSchemaDepth {
		add(fmt.Sprintf("is nested deeper than %d", maxSchemaDepth))
		return
	}
	switch m["type"] {
	case "object":
		o, ok := v.(map[string]any)
		if !ok {
			add("must be an object")
			return
		}
		props, _ := m["properties"].(map[string]any)
		for k := range o {
			if _, ok := props[k]; !ok {
				*errs = append(*errs, FieldError{path + "." + k, "unknown property"})
			}
		}
		if req, ok := m["required"].([]any); ok {
			for _, x := range req {
				k := x.(string)
				if _, ok := o[k]; !ok {
					*errs = append(*errs, FieldError{path + "." + k, "is required"})
				}
			}
		}
		for k, x := range o {
			if p, ok := props[k].(map[string]any); ok {
				validateDepth(p, x, path+"."+k, errs, depth+1)
			}
		}
		// Same semantics as `propertyNames` in packages/protocol/src/schema.ts: every key of the
		// object is validated as a string against the subschema, keyed under the child path.
		if names, ok := m["propertyNames"].(map[string]any); ok {
			keys := make([]string, 0, len(o))
			for k := range o {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				var sub []FieldError
				validateDepth(names, k, path+"."+k, &sub, depth+1)
				for _, e := range sub {
					*errs = append(*errs, FieldError{Path: path + "." + k, Message: "property name \"" + k + "\": " + e.Message})
				}
			}
		}
	case "string":
		s, ok := v.(string)
		if !ok {
			add("must be a string")
			return
		}
		if _, secret := m["x-smush-secret"]; secret && !aliasRE.MatchString(s) {
			add("must be an opaque alias")
		}
		if n, ok := m["minLength"].(float64); ok && utf8.RuneCountInString(s) < int(n) {
			add("is too short")
		}
		if n, ok := m["maxLength"].(float64); ok && utf8.RuneCountInString(s) > int(n) {
			add("is too long")
		}
	case "number", "integer":
		n, ok := number(v)
		if !ok || (m["type"] == "integer" && n != math.Trunc(n)) {
			add("must be a " + m["type"].(string))
			return
		}
		if x, ok := m["minimum"].(float64); ok && n < x {
			add("is below minimum")
		}
		if x, ok := m["maximum"].(float64); ok && n > x {
			add("is above maximum")
		}
	case "boolean":
		if _, ok := v.(bool); !ok {
			add("must be a boolean")
			return
		}
	}
	// Same semantics as `not` in packages/protocol/src/schema.ts: the value must fail the
	// subschema; validating cleanly against it is the error.
	if negated, ok := m["not"].(map[string]any); ok {
		var sub []FieldError
		validateDepth(negated, v, path, &sub, depth+1)
		if len(sub) == 0 {
			add("matches a schema it must not match (not)")
		}
	}
	if a, ok := m["enum"].([]any); ok {
		found := false
		for _, x := range a {
			if reflect.DeepEqual(x, v) {
				found = true
			}
		}
		if !found {
			add("must match an enum value")
		}
	}
}
func number(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, !math.IsNaN(n) && !math.IsInf(n, 0)
	case int:
		return float64(n), true
	case json.Number:
		x, e := n.Float64()
		return x, e == nil
	}
	return 0, false
}
func Validate(schema json.RawMessage, values map[string]any) []FieldError {
	m, e := parse(schema)
	if e != nil {
		return []FieldError{{"$", e.Error()}}
	}
	var errs []FieldError
	validate(m, values, "$", &errs)
	sort.Slice(errs, func(i, j int) bool { return strings.Compare(errs[i].Path, errs[j].Path) < 0 })
	return errs
}
func invalid(errs []FieldError) error {
	return &httpx.Problem{Code: httpx.CodeInvalidArgument, Message: fmt.Sprintf("invalid configuration: %d field error(s)", len(errs)), Details: map[string]any{"fields": errs}}
}
