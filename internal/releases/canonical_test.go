package releases

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestCanonicalSortsAndDropsWhitespace(t *testing.T) {
	m := testManifest(testAppUUID(), 4)
	first := mustCanonical(t, m)
	if i := bytes.IndexByte(first, '\n'); i >= 0 {
		t.Errorf("canonical bytes must contain no newline: %s", first)
	}
	for _, sep := range []string{", ", ": "} {
		if bytes.Contains(first, []byte(sep)) {
			t.Errorf("canonical bytes contain %q: %s", sep, first)
		}
	}
	// Reverse-ordered inputs must canonicalise to the same bytes.
	shuffled := testManifest(testAppUUID(), 4)
	shuffled.Assets = []Asset{shuffled.Assets[1], shuffled.Assets[0]}
	shuffled.Targets = []string{"preview", "watchos", "ios"}
	shuffled.RequestedCapabilities = []string{"voice.dictate", "storage.local"}
	if !bytes.Equal(first, mustCanonical(t, shuffled)) {
		t.Errorf("canonical bytes depend on input order:\n %s\n %s", first, mustCanonical(t, shuffled))
	}
	// Assets come out sorted by path, targets and capabilities sorted too.
	var out map[string]json.RawMessage
	if err := json.Unmarshal(first, &out); err != nil {
		t.Fatalf("canonical is not JSON: %v", err)
	}
	var assets []Asset
	if err := json.Unmarshal(out["assets"], &assets); err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, a := range assets {
		paths = append(paths, a.Path)
	}
	want := []string{"data/notes.json", "icon.png"}
	if strings.Join(paths, ",") != strings.Join(want, ",") {
		t.Errorf("asset order = %v, want %v", paths, want)
	}
	if got := string(out["targets"]); got != `["ios","preview","watchos"]` {
		t.Errorf("targets = %s", got)
	}
	if got := string(out["requestedCapabilities"]); got != `["storage.local","voice.dictate"]` {
		t.Errorf("capabilities = %s", got)
	}
	// Key order in canonical output is lexicographic.
	if !bytes.HasPrefix(first, []byte(`{"appId":`)) {
		t.Errorf("first key is not appId: %s", first[:32])
	}
}

// TestCanonicalIndependentOfInputKeyOrder decodes the same manifest rendered two
// different ways and requires identical canonical bytes, plus lexicographic key
// order in the output: the properties the Swift/Kotlin/TS ports must reproduce.
func TestCanonicalIndependentOfInputKeyOrder(t *testing.T) {
	reordered := `{"createdAt":"2026-12-03T00:00:00Z","assets":[{"bytes":1,"hash":"` + fakeHash("b") +
		`","path":"a"}],"entryBytes":10,"entryObject":"` + fakeHash("a") +
		`","entryKind":"script","targets":["watchos"],"uiProtocolVersion":1,"sdkVersion":"1.0.0",` +
		`"runtimeRange":">=1.0.0 <2.0.0","generation":3,"appUuid":"` + testAppUUID() +
		`","appId":"com.example.idea-inbox","schemaVersion":1,"requestedCapabilities":[],` +
		`"storageSchemaVersion":0}`
	var m1, m2 Manifest
	if err := json.Unmarshal([]byte(reordered), &m1); err != nil {
		t.Fatal(err)
	}
	pretty, err := json.MarshalIndent(&m1, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(pretty, &m2); err != nil {
		t.Fatal(err)
	}
	c1, c2 := mustCanonical(t, &m1), mustCanonical(t, &m2)
	if !bytes.Equal(c1, c2) {
		t.Errorf("rendering changed canonical bytes:\n%s\n%s", c1, c2)
	}
	if !slicesIsSorted(manifestKeys(t, c1)) {
		t.Errorf("canonical keys are not sorted: %v", manifestKeys(t, c1))
	}
}

// manifestKeys returns the object keys of a canonical JSON object in document
// order.
func manifestKeys(t *testing.T, b []byte) []string {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(b))
	tok, err := dec.Token()
	if err != nil || tok != json.Delim('{') {
		t.Fatalf("not an object: %v", err)
	}
	var keys []string
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			t.Fatal(err)
		}
		key, ok := tok.(string)
		if !ok {
			t.Fatalf("expected key token, got %v", tok)
		}
		keys = append(keys, key)
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			t.Fatal(err)
		}
	}
	return keys
}

func slicesIsSorted(s []string) bool {
	for i := 1; i < len(s); i++ {
		if s[i] < s[i-1] {
			return false
		}
	}
	return true
}

func TestCanonicalEscapingAndNumbers(t *testing.T) {
	cases := []struct {
		name string
		in   any
		want string
	}{
		{"int stays integer", map[string]any{"n": int64(12)}, `{"n":12}`},
		{"float without fraction", map[string]any{"n": float64(1)}, `{"n":1}`},
		{"exponent form", map[string]any{"n": 1e21}, `{"n":1e+21}`},
		{"negative zero is zero", map[string]any{"n": negativeZero()}, `{"n":0}`},
		{"key order", map[string]any{"b": 1, "a": 2}, `{"a":2,"b":1}`},
		{"control escape", map[string]any{"s": "a\u0001b"}, `{"s":"a\u0001b"}`},
		{"quote and backslash", map[string]any{"s": "a\"\\b"}, `{"s":"a\"\\b"}`},
		{"unicode stays raw utf8", map[string]any{"s": "í"}, `{"s":"í"}`},
		{"astral plane raw", map[string]any{"s": "😀"}, `{"s":"😀"}`},
		{"del stays raw", map[string]any{"s": "a\x7fb"}, "{\"s\":\"a\x7fb\"}"},
		{"separator stays raw", map[string]any{"s": "a\u2028b"}, "{\"s\":\"a\u2028b\"}"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := canonicalValue(c.in)
			if err != nil {
				t.Fatalf("canonicalValue: %v", err)
			}
			if string(got) != c.want {
				t.Errorf("canonicalValue(%v) = %s, want %s", c.in, got, c.want)
			}
		})
	}
}

func negativeZero() float64 {
	var f float64
	if err := json.Unmarshal([]byte("-0e0"), &f); err != nil {
		panic(err)
	}
	return f
}

func TestCanonicalNilAndConfigSchema(t *testing.T) {
	if _, err := Canonical(nil); err == nil {
		t.Fatal("Canonical(nil) must fail")
	}
	m := testManifest(testAppUUID(), 2)
	withNull := *m
	withNull.ConfigSchema = json.RawMessage("null")
	b := mustCanonical(t, &withNull)
	if !bytes.Contains(b, []byte(`"configSchema":null`)) {
		t.Errorf("explicit null configSchema must be kept: %s", b)
	}
	if bytes.Contains(mustCanonical(t, m), []byte("configSchema")) {
		t.Error("absent configSchema must be omitted")
	}
	bad := *m
	bad.ConfigSchema = json.RawMessage("{not json")
	if _, err := Canonical(&bad); err == nil {
		t.Error("invalid configSchema must fail canonicalisation")
	}
	// A differently-spelled but equal configSchema object canonicalises the same.
	x := *m
	x.ConfigSchema = json.RawMessage(`{"b":1,"a":2}`)
	y := *m
	y.ConfigSchema = []byte("  { \"a\" : 2 , \"b\": 1 } ")
	if !bytes.Equal(mustCanonical(t, &x), mustCanonical(t, &y)) {
		t.Error("configSchema key order must not change canonical bytes")
	}
	// Canonical does not reorder the caller's slices.
	z := testManifest(testAppUUID(), 2)
	if z.Assets[0].Path != "icon.png" {
		t.Fatal("test fixture changed")
	}
	mustCanonical(t, z)
	if z.Assets[0].Path != "icon.png" {
		t.Error("Canonical mutated the caller's asset order")
	}
	if z.Generation != 2 {
		t.Error("Canonical must not renumber")
	}
}

// An empty but present list must canonicalise to [] (not null), so such a manifest still
// verifies after a JSON round trip (found by jobs-build).
func TestCanonicalKeepsEmptyLists(t *testing.T) {
	m := &Manifest{Assets: []Asset{}, Targets: []string{}, RequestedCapabilities: []string{}}
	n := normalize(m)
	if n.Assets == nil || n.Targets == nil || n.RequestedCapabilities == nil {
		t.Fatalf("normalize turned an empty list into nil: %+v", n)
	}
}
