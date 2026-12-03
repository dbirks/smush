package releases

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

// manifestSchemaJSON is a byte-identical copy of protocol/schemas/manifest.v1.json.
// go:embed cannot reach outside the package directory, so the copy lives here and
// TestSchemaCopyIsUpToDate fails the build pipeline if the two ever drift.
//
//go:embed manifest.schema.json
var manifestSchemaJSON []byte

const manifestSchemaURL = "https://smush.local/schemas/manifest.v1.json"

// Size limits (B-03: 2 MiB uncompressed watch JS bundle, 10 MiB phone bundle,
// 10 MiB assets total). The asset total applies to every target set, because the
// watch is the tightest target and B-03 already sets its asset budget at 10 MiB.
const (
	MaxEntryBytesWatch = 2 << 20
	MaxEntryBytesPhone = 10 << 20
	MaxAssetsTotal     = 10 << 20
)

var assetPathOK = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9_.-]*(/[A-Za-z0-9_-][A-Za-z0-9_.-]*)*$`)

var manifestSchema = sync.OnceValue(func() *jsonschema.Schema {
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(manifestSchemaJSON))
	if err != nil {
		panic(fmt.Sprintf("releases: manifest schema: %v", err))
	}
	c := jsonschema.NewCompiler()
	c.AssertFormat()
	if err := c.AddResource(manifestSchemaURL, doc); err != nil {
		panic(fmt.Sprintf("releases: manifest schema: %v", err))
	}
	sch, err := c.Compile(manifestSchemaURL)
	if err != nil {
		panic(fmt.Sprintf("releases: manifest schema: %v", err))
	}
	return sch
})

// ValidateManifest checks m against protocol/schemas/manifest.v1.json and the
// semantic rules that a schema cannot express: no duplicate or traversable
// asset paths, and per-target size limits. Errors are INVALID_ARGUMENT
// *httpx.Problem values carrying details{"field": ...}.
func ValidateManifest(m *Manifest) error {
	if m == nil {
		return invalid("manifest", "manifest is nil")
	}
	if err := validateSchema(m); err != nil {
		return err
	}
	return validateSemantics(m)
}

func validateSchema(m *Manifest) error {
	b, err := json.Marshal(m)
	if err != nil {
		return invalid("manifest", "cannot encode manifest: %v", err)
	}
	v, err := jsonschema.UnmarshalJSON(bytes.NewReader(b))
	if err != nil {
		return invalid("manifest", "cannot decode manifest: %v", err)
	}
	if err := manifestSchema().Validate(v); err != nil {
		var ve *jsonschema.ValidationError
		field := "manifest"
		if errors.As(err, &ve) {
			if loc := firstInstanceLocation(ve); loc != nil {
				field = jsonPointerField(loc)
			}
		}
		return &httpx.Problem{Code: httpx.CodeInvalidArgument,
			Message: truncate("manifest violates manifest.v1.json: "+err.Error(), 1024),
			Details: map[string]any{"field": field}}
	}
	return nil
}

// firstInstanceLocation walks to the deepest first cause, which carries the most
// specific location of the offending value.
func firstInstanceLocation(ve *jsonschema.ValidationError) []string {
	cur := ve
	for len(cur.Causes) > 0 {
		cur = cur.Causes[0]
	}
	return cur.InstanceLocation
}

// jsonPointerField turns ["assets","0","path"] into "assets[0].path".
func jsonPointerField(segs []string) string {
	out := ""
	for _, seg := range segs {
		switch {
		case out == "":
			out = seg
		case allDigits(seg):
			out += "[" + seg + "]"
		default:
			out += "." + seg
		}
	}
	if out == "" {
		return "manifest"
	}
	return out
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

func validateSemantics(m *Manifest) error {
	seen := make(map[string]bool, len(m.Assets))
	var total int64
	for i, a := range m.Assets {
		if a.Path == "" {
			return invalid(fmt.Sprintf("assets[%d].path", i), "empty asset path")
		}
		if reason := pathIssue(a.Path); reason != "" {
			return invalid(fmt.Sprintf("assets[%d].path", i), "asset path %q: %s", a.Path, reason)
		}
		if seen[a.Path] {
			return invalid(fmt.Sprintf("assets[%d].path", i), "duplicate asset path %q", a.Path)
		}
		seen[a.Path] = true
		total += a.Bytes
	}
	if total > MaxAssetsTotal {
		return invalid("assets", "asset bytes %d exceed limit %d", total, MaxAssetsTotal)
	}
	limit := entryLimit(m.Targets)
	if m.EntryBytes > limit {
		return invalid("entryBytes", "entry bytes %d exceed limit %d for targets %v", m.EntryBytes, limit, m.Targets)
	}
	if m.Backend != nil && m.Backend.Kind == "none" && (m.Backend.Object != "" || m.Backend.Image != "") {
		return invalid("backend", "backend kind none must not carry object or image")
	}
	return nil
}

// pathIssue returns "" for a safe relative asset path, else the reason it is
// rejected. Path traversal and absolute paths are refused here rather than
// relying on the schema pattern so the message names the offending rule.
func pathIssue(p string) string {
	switch {
	case p == "":
		return "empty path"
	case strings.ContainsRune(p, '\\'):
		return "backslashes are not allowed"
	case strings.HasPrefix(p, "/"):
		return "absolute paths are not allowed"
	default:
		for _, seg := range strings.Split(p, "/") {
			if seg == ".." {
				return "dot-dot segments are not allowed"
			}
			if seg == "." || seg == "" {
				return "empty or dot segments are not allowed"
			}
		}
		if !assetPathOK.MatchString(p) {
			return "only [A-Za-z0-9_.-] segments are allowed"
		}
	}
	return ""
}

// entryLimit returns the entry-object byte limit for a target set: the
// tightest target wins, so a bundle that claims watchos is held to 2 MiB.
func entryLimit(targets []string) int64 {
	for _, t := range targets {
		if t == "watchos" {
			return MaxEntryBytesWatch
		}
	}
	return MaxEntryBytesPhone
}

func invalid(field, format string, args ...any) error {
	return &httpx.Problem{Code: httpx.CodeInvalidArgument,
		Message: fmt.Sprintf(format, args...),
		Details: map[string]any{"field": field}}
}
