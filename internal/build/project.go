// Package build implements the Smush app build pipeline (B-01, B-02, PKG-04):
// smush.toml loading/validation, esbuild bundling with an import policy, and
// isolated dependency preparation.
package build

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/BurntSushi/toml"
	"github.com/dbirks/smush/internal/httpx"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"
)

//go:embed smush-toml.schema.json
var smushTomlSchema []byte

// TomlBackend is the [backend] table of smush.toml.
type TomlBackend struct {
	Kind       string           `toml:"kind" json:"kind"`
	Entry      string           `toml:"entry" json:"entry,omitempty"`
	Image      string           `toml:"image" json:"image,omitempty"`
	Connection string           `toml:"connection" json:"connection,omitempty"`
	Jobs       []TomlBackendJob `toml:"jobs" json:"jobs,omitempty"`
}

// TomlBackendJob is one [[backend.jobs]] entry: a job kind the backend
// implements (J-01, ARCHITECTURE §12).
type TomlBackendJob struct {
	Type        string `toml:"type" json:"type"`
	SafeToRetry bool   `toml:"safe_to_retry" json:"safeToRetry,omitempty"`
}

// TomlStorage is the [storage] table of smush.toml.
type TomlStorage struct {
	SchemaVersion int    `toml:"schema_version" json:"schema_version,omitempty"`
	Collections   string `toml:"collections" json:"collections,omitempty"`
}

// Toml is the decoded smush.toml (B-01).
type Toml struct {
	Schema         int          `toml:"schema" json:"schema"`
	ID             string       `toml:"id" json:"id"`
	Name           string       `toml:"name" json:"name"`
	Entry          string       `toml:"entry" json:"entry"`
	EntryKind      string       `toml:"entry_kind" json:"entry_kind"`
	Targets        []string     `toml:"targets" json:"targets"`
	MinimumRuntime string       `toml:"minimum_runtime" json:"minimum_runtime,omitempty"`
	Capabilities   []string     `toml:"capabilities" json:"capabilities,omitempty"`
	Launcher       bool         `toml:"launcher" json:"launcher,omitempty"`
	ConfigSchema   string       `toml:"config_schema" json:"config_schema,omitempty"`
	Assets         string       `toml:"assets" json:"assets,omitempty"`
	Backend        *TomlBackend `toml:"backend" json:"backend,omitempty"`
	Storage        *TomlStorage `toml:"storage" json:"storage,omitempty"`
}

// Project is a validated app project directory.
type Project struct {
	Dir             string
	Manifest        Toml
	ConfigSchema    json.RawMessage // nil if none
	CollectionsJSON json.RawMessage
}

func problem(code, message string, details map[string]any) *httpx.Problem {
	return &httpx.Problem{Code: code, Message: message, Details: details}
}

// invalidArgument builds the shared INVALID_ARGUMENT problem with the details
// shape required by the task: {file, field, line?}.
func invalidArgumentAt(field string, line int, format string, args ...any) *httpx.Problem {
	details := map[string]any{"file": "smush.toml"}
	if field != "" {
		details["field"] = field
	}
	if line > 0 {
		details["line"] = line
	}
	return problem(httpx.CodeInvalidArgument, fmt.Sprintf(format, args...), details)
}

func invalidArgument(field, format string, args ...any) *httpx.Problem {
	return invalidArgumentAt(field, 0, format, args...)
}

var (
	schemaOnce sync.Once
	schema     *jsonschema.Schema
	schemaErr  error
)

func loadSchema() (*jsonschema.Schema, error) {
	schemaOnce.Do(func() {
		doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(smushTomlSchema))
		if err != nil {
			schemaErr = fmt.Errorf("parse embedded smush.toml schema: %w", err)
			return
		}
		c := jsonschema.NewCompiler()
		const id = "https://smush.local/schemas/smush-toml.v1.json"
		if err := c.AddResource(id, doc); err != nil {
			schemaErr = err
			return
		}
		schema, schemaErr = c.Compile(id)
	})
	return schema, schemaErr
}

// LoadProject reads and validates <dir>/smush.toml (B-01) and the files it
// references. Errors are *httpx.Problem INVALID_ARGUMENT with details
// {file, field, line?}.
func LoadProject(dir string) (*Project, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, invalidArgument("", "resolve project dir: %v", err)
	}
	root, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return nil, invalidArgument("", "project directory %s: %v", dir, err)
	}
	data, err := os.ReadFile(filepath.Join(root, "smush.toml"))
	if err != nil {
		return nil, invalidArgument("", "read smush.toml: %v", err)
	}
	var t Toml
	md, err := toml.Decode(string(data), &t)
	if err != nil {
		var pe toml.ParseError
		field, line := "", 0
		if errors.As(err, &pe) {
			line = pe.Position.Line
			field = pe.LastKey
		}
		return nil, invalidArgumentAt(field, line, "smush.toml: %v", err)
	}

	// Job-kind declarations (J-01) are checked before the schema pass, so the
	// reported field is backend.jobs[i].type with the right index.
	if err := validateBackendJobs(data, t.Backend); err != nil {
		return nil, err
	}

	// Validate the raw decoded table against the JSON schema. This catches
	// unknown keys (additionalProperties:false), missing required keys and bad
	// value formats before anything else touches the manifest.
	var raw map[string]any
	if err := toml.Unmarshal(data, &raw); err != nil {
		return nil, invalidArgument("", "smush.toml: %v", err)
	}
	normalized, err := toSchemaJSON(raw)
	if err != nil {
		return nil, invalidArgument("", "smush.toml: %v", err)
	}
	sch, err := loadSchema()
	if err != nil {
		return nil, problem(httpx.CodeInternal, fmt.Sprintf("load smush.toml schema: %v", err), nil)
	}
	if err := sch.Validate(normalized); err != nil {
		violations := schemaViolations(err, data)
		msgs := make([]string, 0, len(violations))
		for _, v := range violations {
			msgs = append(msgs, fmt.Sprint(v["message"]))
		}
		first := violations[0]
		for _, v := range violations {
			if l, _ := v["line"].(int); l > 0 {
				first = v
				break
			}
		}
		line, _ := first["line"].(int)
		field, _ := first["field"].(string)
		prob := invalidArgumentAt(field, line, "smush.toml: %s", strings.Join(msgs, "; "))
		prob.Details["violations"] = violations
		return nil, prob
	}
	if und := md.Undecoded(); len(und) > 0 {
		// Belt and braces: schema already rejects unknown keys.
		k := und[0]
		field := strings.Join(k, ".")
		return nil, invalidArgumentAt(field, posLine(data, k...),
			"smush.toml: unknown key %q; remove it or check spelling and the schema version", field)
	}

	// Every manifest-declared entry point must exist inside the project
	// directory (B-02: no escaping via .., symlinks, or backend.entry).
	if err := validateEntry(root, data, t.Entry, "entry", "entry"); err != nil {
		return nil, err
	}
	if t.Backend != nil && t.Backend.Entry != "" {
		if err := validateEntry(root, data, t.Backend.Entry, "backend.entry", "backend", "entry"); err != nil {
			return nil, err
		}
	}

	p := &Project{Dir: root, Manifest: t}
	if t.ConfigSchema != "" {
		b, err := readInside(root, t.ConfigSchema, "config_schema", posLine(data, "config_schema"))
		if err != nil {
			return nil, err
		}
		if !json.Valid(b) {
			return nil, invalidArgumentAt("config_schema", posLine(data, "config_schema"),
				"config_schema %s is not valid JSON", t.ConfigSchema)
		}
		p.ConfigSchema = json.RawMessage(b)
	}
	if t.Storage != nil && t.Storage.Collections != "" {
		b, err := readInside(root, t.Storage.Collections, "storage.collections", posLine(data, "storage", "collections"))
		if err != nil {
			return nil, err
		}
		if !json.Valid(b) {
			return nil, invalidArgumentAt("storage.collections", posLine(data, "storage", "collections"),
				"storage.collections %s is not valid JSON", t.Storage.Collections)
		}
		p.CollectionsJSON = json.RawMessage(b)
	}
	return p, nil
}

// maxBackendJobs bounds [[backend.jobs]] entries (J-01, ARCHITECTURE §12).
const maxBackendJobs = 32

// backendJobType is the J-01 job-kind pattern (protocol/schemas/smush-toml.v1.json).
var backendJobType = regexp.MustCompile(`^[a-z][a-z0-9_.-]{0,63}$`)

func backendJobField(i int) string {
	return fmt.Sprintf("backend.jobs[%d].type", i)
}

// validateBackendJobs checks the [[backend.jobs]] declarations (J-01,
// ARCHITECTURE §12): a declared kind needs a backend.entry, types match
// ^[a-z][a-z0-9_.-]{0,63}$, at most maxBackendJobs per app, no duplicates.
func validateBackendJobs(data []byte, b *TomlBackend) error {
	if b == nil || len(b.Jobs) == 0 {
		return nil
	}
	if b.Entry == "" {
		return invalidArgumentAt("backend.entry", backendJobsLine(data, 0),
			"backend.jobs requires backend.entry: the backend bundle must export a handler for each declared job kind")
	}
	if len(b.Jobs) > maxBackendJobs {
		return invalidArgumentAt("backend.jobs", backendJobsLine(data, maxBackendJobs),
			"at most %d job kinds may be declared in [[backend.jobs]], got %d", maxBackendJobs, len(b.Jobs))
	}
	seen := make(map[string]int, len(b.Jobs))
	for i, j := range b.Jobs {
		if !backendJobType.MatchString(j.Type) {
			return invalidArgumentAt(backendJobField(i), backendJobsLine(data, i),
				"backend.jobs[%d].type %q must match %s", i, j.Type, `^[a-z][a-z0-9_.-]{0,63}$`)
		}
		if first, dup := seen[j.Type]; dup {
			return invalidArgumentAt(backendJobField(i), backendJobsLine(data, i),
				"backend.jobs[%d].type %q duplicates backend.jobs[%d].type", i, j.Type, first)
		}
		seen[j.Type] = i
	}
	return nil
}

// backendJobsLine returns the 1-based line of the i-th [[backend.jobs]] table,
// or 0 when it cannot be found (inline `jobs = [...]` form, comments, ...).
func backendJobsLine(data []byte, i int) int {
	hdr := regexp.MustCompile(`^\s*\[\[\s*backend\.jobs\s*\]\]`)
	found := 0
	for n, ln := range strings.Split(string(data), "\n") {
		if hdr.MatchString(ln) {
			if found == i {
				return n + 1
			}
			found++
		}
	}
	return 0
}

// inside reports whether target is root itself or below it (both cleaned).
func inside(root, target string) bool {
	t, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	return t != ".." && !strings.HasPrefix(t, ".."+string(filepath.Separator))
}

// validateEntry checks one manifest entry point: it must resolve to an existing
// file inside the project directory, following symlinks (B-02, M1-R-003). The
// same check applies to `entry` and `backend.entry`.
func validateEntry(root string, data []byte, rel, field string, keys ...string) error {
	line := posLine(data, keys...)
	abs := filepath.Join(root, filepath.FromSlash(rel))
	if _, err := os.Stat(abs); err != nil {
		return invalidArgumentAt(field, line, "%s %q: %v", field, rel, err)
	}
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return invalidArgumentAt(field, line, "%s %q: %v", field, rel, err)
	}
	if !inside(root, real) {
		return invalidArgumentAt(field, line,
			"%s %q resolves outside the project directory; entries must stay inside the project", field, rel)
	}
	return nil
}

// readInside reads a manifest-referenced file that must stay inside root.
func readInside(root, rel, field string, line int) ([]byte, error) {
	abs := filepath.Join(root, filepath.FromSlash(rel))
	real, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return nil, invalidArgumentAt(field, line, "%s %q: %v", field, rel, err)
	}
	if !inside(root, real) {
		return nil, invalidArgumentAt(field, line,
			"%s %q resolves outside the project directory", field, rel)
	}
	b, err := os.ReadFile(real)
	if err != nil {
		return nil, invalidArgumentAt(field, line, "%s %q: %v", field, rel, err)
	}
	return b, nil
}

// toSchemaJSON converts a TOML-decoded map into the JSON value form the
// jsonschema library expects (json.Number for integers etc.).
func toSchemaJSON(v any) (any, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return jsonschema.UnmarshalJSON(bytes.NewReader(b))
}

// posLine returns the line of a (possibly nested) TOML key by scanning the
// raw file text, or 0 when not found.
func posLine(data []byte, keys ...string) int {
	lines := strings.Split(string(data), "\n")
	if len(keys) == 0 {
		return 0
	}
	if len(keys) == 1 {
		re1 := regexp.MustCompile(`^\s*"?` + regexp.QuoteMeta(keys[0]) + `"?\s*(=|\.\w+\s*=|\s*=\s*\{)`)
		re2 := regexp.MustCompile(`^\s*\[\[?` + regexp.QuoteMeta(keys[0]) + `\]?\]`)
		for i, ln := range lines {
			if re1.MatchString(ln) || re2.MatchString(ln) {
				return i + 1
			}
		}
		return 0
	}
	// Nested key: find its table header, then the key inside that table.
	parent := strings.Join(keys[:len(keys)-1], ".")
	hdr := regexp.MustCompile(`^\s*\[\[?` + regexp.QuoteMeta(parent) + `\]?\]`)
	inTable := false
	keyRE := regexp.MustCompile(`^\s*"?` + regexp.QuoteMeta(keys[len(keys)-1]) + `"?\s*=`)
	otherHdr := regexp.MustCompile(`^\s*\[`)
	for i, ln := range lines {
		if hdr.MatchString(ln) {
			inTable = true
			continue
		}
		if inTable {
			if keyRE.MatchString(ln) {
				return i + 1
			}
			if otherHdr.MatchString(ln) {
				inTable = false
			}
		}
	}
	return 0
}

// schemaViolations flattens a jsonschema ValidationError into detail entries
// {field, line?, message}, mapping instance locations back onto TOML keys.
func schemaViolations(err error, data []byte) []map[string]any {
	ve, ok := err.(*jsonschema.ValidationError)
	if !ok {
		return []map[string]any{{"field": "", "message": err.Error()}}
	}
	var out []map[string]any
	var walk func(*jsonschema.ValidationError)
	walk = func(v *jsonschema.ValidationError) {
		if len(v.Causes) == 0 {
			field := strings.Join(v.InstanceLocation, ".")
			line := 0
			if len(v.InstanceLocation) > 0 {
				line = posLine(data, v.InstanceLocation...)
			} else if req, ok := v.ErrorKind.(*kind.Required); ok && len(req.Missing) > 0 {
				sort.Strings(req.Missing)
				field = req.Missing[0]
			} else if ap, ok := v.ErrorKind.(*kind.AdditionalProperties); ok && len(ap.Properties) > 0 {
				sort.Strings(ap.Properties)
				field = ap.Properties[0]
				line = posLine(data, field)
			}
			out = append(out, map[string]any{"field": field, "line": line, "message": trimPrefix(v.Error())})
			return
		}
		for _, c := range v.Causes {
			walk(c)
		}
	}
	walk(ve)
	if len(out) == 0 {
		out = append(out, map[string]any{"field": "", "message": trimPrefix(ve.Error())})
	}
	return out
}

func trimPrefix(s string) string {
	// Validation messages embed the schema URL on several lines; keep them short.
	if i := strings.Index(s, "\n"); i >= 0 && strings.Contains(s[:i], "schema") {
		s = strings.TrimSpace(s[:i])
	}
	return strings.TrimSpace(s)
}
