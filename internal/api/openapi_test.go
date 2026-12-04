package api

import (
	"context"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/dbirks/smush/internal/config"
	"github.com/dbirks/smush/internal/httpx"
)

// openAPISpecFile is the checked-in OpenAPI 3.1 document (API-01). It is JSON so these tests read it
// with encoding/json: no YAML parser is an approved dependency, and JSON is valid YAML 1.2.
const openAPISpecFile = "../../api/openapi.json"

var specMethods = map[string]bool{
	"GET": true, "PUT": true, "POST": true, "DELETE": true,
	"OPTIONS": true, "HEAD": true, "PATCH": true, "TRACE": true,
}

// pathParamRe extracts {name} templates, including the Go mux catch-all wildcard {name...}
// (audit §4.4): the five /apps/{id}/backend/{path...} operations declare a free-form "path..."
// parameter, and the regex must bite on it so an undeclared wildcard fails the check.
var pathParamRe = regexp.MustCompile(`\{([A-Za-z_][A-Za-z0-9_]*(?:\.\.\.)?)\}`)

type openAPIDoc struct {
	OpenAPI    string                    `json:"openapi"`
	Info       map[string]any            `json:"info"`
	Servers    []map[string]any          `json:"servers"`
	Paths      map[string]map[string]any `json:"paths"`
	Components map[string]map[string]any `json:"components"`
	Planned    []openAPIPlanned          `json:"x-smush-planned"`
}

type openAPIPlanned struct {
	Method string `json:"method"`
	Path   string `json:"path"`
	Owner  string `json:"x-smush-package"`
	Auth   string `json:"x-smush-auth"`
	Scope  string `json:"x-smush-scope"`
	Note   string `json:"note"`
}

// TestOpenAPIDrift is the AC-27 route-drift check: the route table the admin router mounts (the very
// same Server.routeGroups call mountRoutes consumes) and api/openapi.json must agree on every
// METHOD + path pair, in both directions. Spec paths are relative to the /api/v1 server base; routes
// mounted at the server root carry x-smush-root.
func TestOpenAPIDrift(t *testing.T) {
	doc := loadOpenAPISpec(t)
	groups := openAPIInventoryGroups(t)

	if doc.OpenAPI != "3.1.0" {
		t.Errorf("openapi = %q, want \"3.1.0\"", doc.OpenAPI)
	}
	if title, _ := doc.Info["title"].(string); !strings.Contains(strings.ToLower(title), "smush") {
		t.Errorf("info.title = %q, want it to mention Smush", title)
	}
	if v, _ := doc.Info["version"].(string); v == "" {
		t.Error("info.version missing")
	}
	if len(doc.Servers) == 0 {
		t.Fatal("servers: empty, want the /api/v1 base first")
	}
	if url, _ := doc.Servers[0]["url"].(string); url != "/api/v1" {
		t.Errorf("servers[0].url = %q, want \"/api/v1\"", url)
	}
	for _, name := range []string{"Error", "SmushError", "Page"} {
		if _, ok := doc.Components["schemas"][name]; !ok {
			t.Errorf("components.schemas.%s missing", name)
		}
	}
	for _, name := range []string{"adminBearer", "adminSession", "deviceDPoP"} {
		if _, ok := doc.Components["securitySchemes"][name]; !ok {
			t.Errorf("components.securitySchemes.%s missing", name)
		}
	}

	var serverKeys []string
	ownerOf := map[string]string{}
	for _, g := range groups {
		for _, rt := range g.routes {
			k := routeKey(rt)
			serverKeys = append(serverKeys, k)
			ownerOf[k] = g.owner
		}
	}
	sort.Strings(serverKeys)

	specKeys := openAPISpecRoutes(t, doc)
	planned := openAPIPlannedRoutes(t, doc)

	var missingInSpec, extraInSpec, plannedNowMounted []string
	for _, k := range serverKeys {
		if !specKeys[k] {
			missingInSpec = append(missingInSpec, k+" (owner "+ownerOf[k]+")")
		}
		if own, ok := planned[k]; ok {
			plannedNowMounted = append(plannedNowMounted, k+" (listed under x-smush-planned, owner "+own+")")
		}
	}
	for k := range specKeys {
		if !contains(serverKeys, k) {
			extraInSpec = append(extraInSpec, k)
		}
	}
	sort.Strings(missingInSpec)
	sort.Strings(extraInSpec)
	sort.Strings(plannedNowMounted)

	if len(missingInSpec) > 0 {
		t.Errorf("%d mounted route(s) missing from %s:\n  %s", len(missingInSpec), openAPISpecFile, joinLines(missingInSpec))
	}
	if len(extraInSpec) > 0 {
		t.Errorf("%d path+method(s) in %s are not mounted by the server:\n  %s", len(extraInSpec), openAPISpecFile, joinLines(extraInSpec))
	}
	if len(plannedNowMounted) > 0 {
		t.Errorf("%d route(s) are mounted but still listed under x-smush-planned; move them into paths:\n  %s",
			len(plannedNowMounted), joinLines(plannedNowMounted))
	}

	// Documented operations must carry the ownership and auth annotations, a summary, a success
	// response and the structured error response (API-01).
	for _, g := range groups {
		for _, rt := range g.routes {
			k := routeKey(rt)
			path, method := splitRoute(k)
			op, ok := doc.Paths[path][strings.ToLower(method)].(map[string]any)
			if !ok {
				continue // already reported as missing
			}
			if pkg, _ := op["x-smush-package"].(string); pkg != g.owner {
				t.Errorf("%s: x-smush-package = %q, route group owner is %q", k, pkg, g.owner)
			}
			if got, _ := op["x-smush-auth"].(string); !oneOf(got, "none", "admin", "device", "any") {
				t.Errorf("%s: x-smush-auth = %q, want none|admin|device|any", k, got)
			}
			if summary, _ := op["summary"].(string); summary == "" {
				t.Errorf("%s: missing summary", k)
			}
			if boolOr(op["x-smush-root"]) != rt.Root {
				t.Errorf("%s: x-smush-root = %v, route says %v", k, boolOr(op["x-smush-root"]), rt.Root)
			}
			if got := opScope(op); got != rt.Scope {
				t.Errorf("%s: x-smush-scope = %q, route says %q", k, got, rt.Scope)
			}
			checkResponses(t, k, doc, op)
		}
	}
}

// TestOpenAPISecurityMatchesRouteAuth checks the spec's security and scope annotations against the
// httpx values on each route, so documented security cannot drift from what the middleware enforces.
func TestOpenAPISecurityMatchesRouteAuth(t *testing.T) {
	doc := loadOpenAPISpec(t)
	for _, rt := range flatRoutes(openAPIInventoryGroups(t)) {
		k := routeKey(rt)
		path, method := splitRoute(k)
		op, ok := doc.Paths[path][strings.ToLower(method)].(map[string]any)
		if !ok {
			continue // the drift test reports it
		}
		if got, want := declaredAuth(op), authLabelOf(rt); got != want {
			t.Errorf("%s: security resolves to %q, route auth is %q", k, got, want)
		}
		if got, want := opScope(op), rt.Scope; got != want {
			t.Errorf("%s: x-smush-scope = %q, route scope is %q", k, got, want)
		}
	}
}

// TestOpenAPIPathParameters checks that every {param} in a documented path is declared as a required
// in:path parameter with a schema, and that no declared path parameter is absent from the template.
func TestOpenAPIPathParameters(t *testing.T) {
	doc := loadOpenAPISpec(t)
	for path, item := range doc.Paths {
		want := pathParamNames(path)
		for method, v := range item {
			m := strings.ToUpper(method)
			if !specMethods[m] {
				continue
			}
			op, _ := v.(map[string]any)
			declared := map[string]map[string]any{}
			for _, p := range paramList(op, item) {
				if in, _ := p["in"].(string); in == "path" {
					name, _ := p["name"].(string)
					declared[name] = p
				}
			}
			for _, name := range want {
				p, ok := declared[name]
				if !ok {
					t.Errorf("%s %s: path parameter %q is not declared", m, path, name)
					continue
				}
				if req, _ := p["required"].(bool); !req {
					t.Errorf("%s %s: path parameter %q is not required", m, path, name)
				}
				if _, ok := p["schema"]; !ok {
					t.Errorf("%s %s: path parameter %q has no schema", m, path, name)
				}
			}
			for name := range declared {
				if !contains(want, name) {
					t.Errorf("%s %s: declared path parameter %q is not in the path template", m, path, name)
				}
			}
		}
	}
}

// TestOpenAPIErrorCodesHaveStatusEntries is audit recommendation 7(d): every code in an
// operation's x-smush-error-codes maps to an HTTP status through httpx.Status, and that status
// must appear as a response entry of the operation. Without this, a documented TIMEOUT could
// silently lack a 504 entry and generated clients would treat the real response as undocumented.
// Operations marked x-smush-no-error-envelope (e.g. GET /readyz, whose 503 body is the readiness
// status document, not an Error) carry no codes and are skipped.
func TestOpenAPIErrorCodesHaveStatusEntries(t *testing.T) {
	doc := loadOpenAPISpec(t)
	for path, item := range doc.Paths {
		for method, v := range item {
			m := strings.ToUpper(method)
			if !specMethods[m] {
				continue
			}
			op, _ := v.(map[string]any)
			codes, _ := op["x-smush-error-codes"].([]any)
			if len(codes) == 0 && boolOr(op["x-smush-no-error-envelope"]) {
				continue
			}
			responses, _ := op["responses"].(map[string]any)
			for _, c := range codes {
				code, _ := c.(string)
				status := strconv.Itoa(httpx.Status(code))
				if _, ok := responses[status]; !ok {
					t.Errorf("%s %s: code %s maps to HTTP %s via httpx.Status, but responses has no %q entry",
						m, path, code, status, status)
				}
			}
		}
	}
}

// ownerCodeExclusions lists codes a route-group owner package emits in non-test Go that are
// honestly absent from that owner's operations, with the reason each does not belong there.
// It is the escape hatch of TestOpenAPIEmittedCodesDocumented and must stay small and justified.
var ownerCodeExclusions = map[string]map[string]string{
	// internal/api is shared plumbing, not a domain package: middleware.go answers unmounted paths
	// under /api/v1 with NOT_FOUND (not an operation; audit §4.3/recommendation 5 models it), and
	// wire.go's lookupAppSchema helper surfaces NOT_FOUND through appconfig's
	// GET /apps/{id}/config/schema, where it is documented.
	"api": {httpx.CodeNotFound: "shared catch-all (middleware.go) and a helper surfaced under another owner's operation (wire.go lookupAppSchema)"},
}

// TestOpenAPIEmittedCodesDocumented is audit recommendation 7(c): every httpx.Code* literal in a
// route group's owning package (including its subpackages, e.g. backend/wasm) must appear in the
// x-smush-error-codes of at least one operation owned by that package. This catches packages that
// grow new error paths without the spec learning about them.
func TestOpenAPIEmittedCodesDocumented(t *testing.T) {
	doc := loadOpenAPISpec(t)
	groups := openAPIInventoryGroups(t)

	httpxConsts := map[string]string{
		"CodeUnavailable": httpx.CodeUnavailable, "CodeDenied": httpx.CodeDenied,
		"CodeOffline": httpx.CodeOffline, "CodeQuota": httpx.CodeQuota,
		"CodeTimeout": httpx.CodeTimeout, "CodeInvalidArgument": httpx.CodeInvalidArgument,
		"CodeConflict": httpx.CodeConflict, "CodeStaleRevision": httpx.CodeStaleRevision,
		"CodeIncompatible": httpx.CodeIncompatible, "CodeInternal": httpx.CodeInternal,
		"CodeUnauthenticated": httpx.CodeUnauthenticated, "CodeForbidden": httpx.CodeForbidden,
		"CodeNotFound": httpx.CodeNotFound, "CodeCancelled": httpx.CodeCancelled,
	}

	documented := map[string]map[string]bool{}
	for _, g := range groups {
		if documented[g.owner] == nil {
			documented[g.owner] = map[string]bool{}
		}
		for _, rt := range g.routes {
			path, method := splitRoute(routeKey(rt))
			op, ok := doc.Paths[path][strings.ToLower(method)].(map[string]any)
			if !ok {
				continue // the drift test reports it
			}
			for _, c := range opCodes(op) {
				documented[g.owner][c] = true
			}
		}
	}

	for _, g := range groups {
		dir := filepath.Join("..", g.owner)
		emitted := packageEmittedCodes(t, dir, httpxConsts)
		for code := range emitted {
			if documented[g.owner][code] {
				continue
			}
			if reason := ownerCodeExclusions[g.owner][code]; reason != "" {
				continue
			}
			t.Errorf("owner %q: package %s emits %s but no %s-owned operation documents it in x-smush-error-codes; fix the spec", g.owner, dir, code, g.owner)
		}
	}
}

// packageEmittedCodes AST-scans the non-test Go files of a package directory (recursively, so
// driver subpackages count) for httpx.Code* selector literals and returns the code values used.
func packageEmittedCodes(t *testing.T, dir string, consts map[string]string) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		file, perr := parser.ParseFile(token.NewFileSet(), p, nil, 0)
		if perr != nil {
			return fmt.Errorf("parse %s: %w", p, perr)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			x, ok := sel.X.(*ast.Ident)
			if !ok || x.Name != "httpx" {
				return true
			}
			if v, ok := consts[sel.Sel.Name]; ok {
				out[v] = true
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Errorf("scan %s: %v", dir, err)
	}
	return out
}

func opCodes(op map[string]any) []string {
	list, _ := op["x-smush-error-codes"].([]any)
	var out []string
	for _, c := range list {
		if s, ok := c.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// TestOpenAPIPlannedEntriesAreDocumented checks the planned-route inventory shape, and that no
// planned entry is also documented as a live operation.
func TestOpenAPIPlannedEntriesAreDocumented(t *testing.T) {
	doc := loadOpenAPISpec(t)
	if len(doc.Planned) == 0 {
		t.Fatal("x-smush-planned is empty; API-01 requires the planned route inventory")
	}
	for _, p := range doc.Planned {
		key := strings.ToUpper(p.Method) + " " + p.Path
		if !specMethods[strings.ToUpper(p.Method)] {
			t.Errorf("x-smush-planned %s: unknown method %q", key, p.Method)
		}
		if p.Owner == "" {
			t.Errorf("x-smush-planned %s: missing x-smush-package", key)
		}
		if !oneOf(p.Auth, "none", "admin", "device", "any") {
			t.Errorf("x-smush-planned %s: x-smush-auth = %q, want none|admin|device|any", key, p.Auth)
		}
		if p.Note == "" {
			t.Errorf("x-smush-planned %s: missing note", key)
		}
		if op, ok := doc.Paths[p.Path][strings.ToLower(p.Method)].(map[string]any); ok && op != nil {
			t.Errorf("x-smush-planned %s: also documented as a live operation under paths", key)
		}
	}
}

// TestOpenAPISpecPathsAreRelative pins the base-URL convention: paths are relative to the /api/v1
// server base and one path item may not mix root-mounted and base-relative operations.
func TestOpenAPISpecPathsAreRelative(t *testing.T) {
	doc := loadOpenAPISpec(t)
	for path, item := range doc.Paths {
		if !strings.HasPrefix(path, "/") {
			t.Errorf("path %q: must start with /", path)
			continue
		}
		if strings.HasPrefix(path, "/api/v1") {
			t.Errorf("path %q: must be relative to the /api/v1 server base (drop the prefix)", path)
			continue
		}
		roots := map[string]bool{}
		for method, v := range item {
			m := strings.ToUpper(method)
			if !specMethods[m] {
				continue
			}
			op, _ := v.(map[string]any)
			roots[fmt.Sprintf("%v", boolOr(op["x-smush-root"]))] = true
		}
		if len(roots) > 1 {
			t.Errorf("path %q: mixes root-mounted and base-relative operations", path)
		}
	}
}

// TestOpenAPISmushErrorMatchesProtocolSchema keeps the documented error shape aligned with the
// canonical wire schema in protocol/schemas/error.v1.json, which API-01 copies into this document.
func TestOpenAPISmushErrorMatchesProtocolSchema(t *testing.T) {
	doc := loadOpenAPISpec(t)
	canonicalPath, err := filepath.Abs("../../protocol/schemas/error.v1.json")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(canonicalPath)
	if err != nil {
		t.Fatalf("read canonical schema: %v", err)
	}
	var canonical struct {
		Type                 string         `json:"type"`
		AdditionalProperties bool           `json:"additionalProperties"`
		Required             []string       `json:"required"`
		Properties           map[string]any `json:"properties"`
	}
	if err := json.Unmarshal(raw, &canonical); err != nil {
		t.Fatalf("parse canonical schema: %v", err)
	}
	var specErr struct {
		Type                 string   `json:"type"`
		AdditionalProperties bool     `json:"additionalProperties"`
		Required             []string `json:"required"`
		Properties           struct {
			Code struct {
				Enum []string `json:"enum"`
			} `json:"code"`
			Message struct {
				MaxLength int `json:"maxLength"`
			} `json:"message"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(mustJSON(t, doc.Components["schemas"]["SmushError"]), &specErr); err != nil {
		t.Fatalf("parse documented SmushError: %v", err)
	}
	sort.Strings(canonical.Required)
	sort.Strings(specErr.Required)
	if got, want := strings.Join(specErr.Required, ","), strings.Join(canonical.Required, ","); got != want {
		t.Errorf("SmushError required = [%s], canonical schema says [%s]", got, want)
	}
	if specErr.Type != canonical.Type || specErr.AdditionalProperties != canonical.AdditionalProperties {
		t.Errorf("SmushError type/additionalProperties = %s/%v, canonical %s/%v",
			specErr.Type, specErr.AdditionalProperties, canonical.Type, canonical.AdditionalProperties)
	}
	var canonicalCode struct {
		Enum []string `json:"enum"`
	}
	if err := json.Unmarshal(mustJSON(t, canonical.Properties["code"]), &canonicalCode); err != nil {
		t.Fatal(err)
	}
	got, want := sortedStrings(specErr.Properties.Code.Enum), sortedStrings(canonicalCode.Enum)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("SmushError code enum diverges from %s\n spec: %v\n file: %v", canonicalPath, got, want)
	}
	known := map[string]bool{}
	for _, c := range specErr.Properties.Code.Enum {
		known[c] = true
	}
	for _, c := range []string{httpx.CodeUnavailable, httpx.CodeDenied, httpx.CodeOffline, httpx.CodeQuota, httpx.CodeTimeout,
		httpx.CodeInvalidArgument, httpx.CodeConflict, httpx.CodeStaleRevision, httpx.CodeIncompatible, httpx.CodeInternal,
		httpx.CodeUnauthenticated, httpx.CodeForbidden, httpx.CodeNotFound, httpx.CodeCancelled} {
		if !known[c] {
			t.Errorf("SmushError code enum is missing httpx code %q", c)
		}
	}
	if specErr.Properties.Message.MaxLength == 0 {
		t.Error("SmushError.message must document a maxLength")
	}
}

// checkResponses validates one operation's responses: a success response, a $ref'd error response
// per documented code, a default error response, and codes that exist in SmushError.
func checkResponses(t *testing.T, key string, doc openAPIDoc, op map[string]any) {
	t.Helper()
	responses, _ := op["responses"].(map[string]any)
	if len(responses) == 0 {
		t.Errorf("%s: no responses documented", key)
		return
	}
	ok2xx := false
	for code, body := range responses {
		switch {
		case strings.HasPrefix(code, "2"):
			ok2xx = true
		case strings.HasPrefix(code, "4"), strings.HasPrefix(code, "5"), code == "default":
			ref, _ := asMap(body)["$ref"].(string)
			if !strings.HasPrefix(ref, "#/components/responses/") {
				t.Errorf("%s: error response %s must $ref a components/responses entry, got %q", key, code, ref)
				continue
			}
			name := strings.TrimPrefix(ref, "#/components/responses/")
			entry, ok := doc.Components["responses"][name]
			if !ok {
				t.Errorf("%s: error response %s references unknown component %q", key, code, name)
				continue
			}
			if !boolOr(asMap(entry)["x-smush-no-error-envelope"]) && !strings.Contains(string(mustJSON(t, entry)), "#/components/schemas/Error") {
				t.Errorf("%s: components.responses.%s does not carry the Error envelope schema", key, name)
			}
		}
	}
	if !ok2xx {
		t.Errorf("%s: no 2xx response documented", key)
	}
	if _, ok := responses["default"]; !ok {
		t.Errorf("%s: no default error response documented", key)
	}
	codes, _ := op["x-smush-error-codes"].([]any)
	if len(codes) == 0 && !boolOr(op["x-smush-no-error-envelope"]) {
		t.Errorf("%s: x-smush-error-codes is empty; list the codes that can occur (API-01), or mark the operation x-smush-no-error-envelope if it never returns one", key)
	}
	known := map[string]bool{}
	var schema struct {
		Properties struct {
			Code struct {
				Enum []string `json:"enum"`
			} `json:"code"`
		} `json:"properties"`
	}
	_ = json.Unmarshal(mustJSON(t, doc.Components["schemas"]["SmushError"]), &schema)
	for _, c := range schema.Properties.Code.Enum {
		known[c] = true
	}
	for _, c := range codes {
		code, _ := c.(string)
		if !known[code] {
			t.Errorf("%s: x-smush-error-codes contains %q, which is not in components.schemas.SmushError", key, code)
		}
	}
}

// openAPIInventoryGroups builds a Server against a temp home (no listeners started) and returns the
// route groups exactly as the admin router mounts them.
func openAPIInventoryGroups(t *testing.T) []routeGroup {
	t.Helper()
	paths, err := config.ResolvePaths(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	srv, err := New(context.Background(), Options{
		Paths:  paths,
		Server: config.Server{Listen: "127.0.0.1:0", PreviewListen: "127.0.0.1:0", LogLevel: "warn"},
		Log:    slog.New(slog.NewJSONHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatalf("build server for the route inventory: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	groups := srv.routeGroups()
	if len(groups) == 0 {
		t.Fatal("server route table has no groups")
	}
	for _, g := range groups {
		if g.owner == "" || len(g.routes) == 0 {
			t.Fatalf("route group %q declares no routes", g.owner)
		}
	}
	return groups
}

func loadOpenAPISpec(t *testing.T) openAPIDoc {
	t.Helper()
	path, err := filepath.Abs(openAPISpecFile)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read spec: %v", err)
	}
	var doc openAPIDoc
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatalf("parse spec %s: %v", path, err)
	}
	if doc.Paths == nil {
		t.Fatalf("spec %s has no paths object", path)
	}
	return doc
}

func openAPISpecRoutes(t *testing.T, doc openAPIDoc) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	for path, item := range doc.Paths {
		for method, op := range item {
			m := strings.ToUpper(method)
			if !specMethods[m] {
				continue // shared parameters, $ref, spec extensions
			}
			if _, ok := op.(map[string]any); !ok {
				t.Errorf("%s %s: operation is not an object", m, path)
				continue
			}
			key := m + " " + path
			if out[key] {
				t.Errorf("duplicate operation %s in %s", key, openAPISpecFile)
			}
			out[key] = true
		}
	}
	return out
}

// openAPIPlannedRoutes indexes the planned inventory; planned paths may be written with or without
// the /api/v1 base.
func openAPIPlannedRoutes(t *testing.T, doc openAPIDoc) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, p := range doc.Planned {
		if p.Method == "" || p.Path == "" {
			t.Errorf("x-smush-planned entry %q %q: method and path are required", p.Method, p.Path)
			continue
		}
		out[strings.ToUpper(p.Method)+" "+strings.TrimPrefix(p.Path, "/api/v1")] = p.Owner
	}
	return out
}

// routeKey renders a route the way the spec documents it: METHOD plus the pattern as the owning
// package declared it (patterns are already relative to the /api/v1 base).
func routeKey(rt httpx.Route) string {
	method := rt.Method
	if method == "" {
		method = http.MethodGet
	}
	return strings.ToUpper(method) + " " + rt.Pattern
}

func flatRoutes(groups []routeGroup) []httpx.Route {
	var out []httpx.Route
	for _, g := range groups {
		out = append(out, g.routes...)
	}
	return out
}

func splitRoute(k string) (path, method string) {
	method, path, _ = strings.Cut(k, " ")
	return path, method
}

func authLabelOf(rt httpx.Route) string {
	switch rt.Auth {
	case httpx.AuthNone:
		return "none"
	case httpx.AuthAdmin:
		return "admin"
	case httpx.AuthDevice:
		return "device"
	default:
		return "any"
	}
}

// declaredAuth reduces an operation's security requirements to the x-smush-auth vocabulary. It reads
// only the security array, so comparing it with x-smush-auth is an independent check.
func declaredAuth(op map[string]any) string {
	sec, ok := op["security"].([]any)
	if !ok || len(sec) == 0 {
		return "none"
	}
	kinds := map[string]bool{}
	for _, requirement := range sec {
		alternatives, _ := requirement.(map[string]any)
		for name := range alternatives {
			switch name {
			case "adminBearer", "adminSession":
				kinds["admin"] = true
			case "deviceDPoP":
				kinds["device"] = true
			}
		}
	}
	switch {
	case kinds["admin"] && kinds["device"]:
		return "any"
	case kinds["admin"]:
		return "admin"
	case kinds["device"]:
		return "device"
	default:
		return "unknown"
	}
}

func opScope(op map[string]any) string {
	s, _ := op["x-smush-scope"].(string)
	return s
}

func pathParamNames(path string) []string {
	var out []string
	for _, m := range pathParamRe.FindAllStringSubmatch(path, -1) {
		out = append(out, m[1])
	}
	return out
}

// paramList merges operation-level and path-item-level parameters.
func paramList(op, item map[string]any) []map[string]any {
	var out []map[string]any
	for _, src := range []any{op["parameters"], item["parameters"]} {
		list, _ := src.([]any)
		for _, p := range list {
			if m, ok := p.(map[string]any); ok {
				out = append(out, m)
			}
		}
	}
	return out
}

func boolOr(v any) bool {
	b, _ := v.(bool)
	return b
}

func asMap(v any) map[string]any {
	m, _ := v.(map[string]any)
	return m
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func oneOf(v string, options ...string) bool {
	for _, o := range options {
		if v == o {
			return true
		}
	}
	return false
}

func joinLines(xs []string) string { return "\n  " + strings.Join(xs, "\n  ") }

func contains(xs []string, v string) bool {
	for _, x := range xs {
		if x == v {
			return true
		}
	}
	return false
}

func sortedStrings(xs []string) []string {
	out := append([]string(nil), xs...)
	sort.Strings(out)
	return out
}
