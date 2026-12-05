package httpx

// Problem-code gate (RR35-001; reach widened by RR36-002, promotion pinned by RR36-003).
//
// packages/client/src/index.ts maps any code outside the closed protocol enum to INTERNAL, so a
// server that emits a code of its own invention teaches control-plane callers a false statement:
// they see INTERNAL where the server meant "approve this and resend". The protocol pin in
// internal/api only compares error.v1.json to ERROR_CODES, so no other gate can see that class of
// mistake here. This file enforces the claim the client comment makes in three parts:
//
//  1. TestProblemCodesAreConstants walks every non-test Go file under internal/ and cmd/ and fails
//     on any string literal written into a Problem code position: the keyed Code field or the
//     unkeyed first field (Problem's field order starts with Code) of a Problem composite literal,
//     a p.Code = "…" assignment, or the first argument of this package's Errorf. Every such
//     literal must equal one of this package's Code* constant values.
//  2. TestProblemCodeVocabularyIsPromoted parses the same Code* constants and requires their value
//     set to equal the code enum of protocol/schemas/error.v1.json exactly — a constant the
//     protocol does not know and a protocol code without a constant both fail.
//  3. That test also calls Status() for every enum code and compares against a pinned table, so a
//     constant promoted without its Status() case lands in the 500 default branch and fails.
//
// Together they mean a new code has to be promoted (constant + error.v1.json + ERROR_CODES +
// Status + tests) instead of being typed into a handler.
//
// It reads the tree with go/ast rather than grepping, so `Code: "NOT_FOUND"` inside a comment or a
// string does not trip it and `httpx.Errorf("FOO", …)` does. fmt.Errorf and other packages' Errorf
// are ignored: only this package's constructor is a Problem builder. Limits, stated so no reader
// treats the guard as exhaustive: it inspects literals only, so a code that arrives through a
// variable or a helper parameter (internal/build/project.go takes `code string`,
// internal/jobs/worker.go forwards toProblem(err).Code) is checked only where it is finally
// written as a literal — part 2 is what bounds such a value once it names a constant. scripts/
// holds test-harness commands and is outside the walk. The p.Code assignment check parses without
// type info, so it fires on any `.Code = <literal>`, not only Problem.Code; the tree has no other
// such field, and a false trip is fixed by renaming the field, not by weakening the gate.

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
)

func TestProblemCodesAreConstants(t *testing.T) {
	root := repoRootForGate(t)
	allowed := declaredProblemCodes(t, filepath.Join(root, "internal", "httpx"))

	// Walk both first-party trees that can build a Problem (RR36-002): internal/ holds the servers,
	// cmd/ holds the binaries that link them. A checkout without cmd/ is tolerated the way the
	// walk already tolerates an unreadable subtree; without internal/ the gate is not running.
	var checked int
	var bad []string
	for _, dir := range []string{filepath.Join(root, "internal"), filepath.Join(root, "cmd")} {
		if st, err := os.Stat(dir); err != nil || !st.IsDir() {
			if dir == filepath.Join(root, "internal") {
				t.Fatalf("%s is missing; the gate is not running", dir)
			}
			continue
		}
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			rel, e := filepath.Rel(root, path)
			if e != nil {
				rel = path
			}
			violations, e := problemCodeLiterals(rel, path, allowed)
			if e != nil {
				return e
			}
			checked++
			bad = append(bad, violations...)
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	// A gate that walked nothing would pass silently, which is the failure mode RR35-005 names.
	if checked == 0 {
		t.Fatal("walked no non-test Go files under internal/ or cmd/; the gate is not running")
	}
	if len(bad) > 0 {
		sort.Strings(bad)
		t.Errorf("%d problem-code string literal(s) under internal/ and cmd/ are outside the Code* vocabulary "+
			"(%s); use the constant, or promote a new code through error.v1.json, ERROR_CODES, Status() "+
			"and a test:\n%s", len(bad), strings.Join(allowedList(allowed), ", "), strings.Join(bad, "\n"))
	}
}

// protocolStatusExpectations pins the HTTP verdict every protocol code must have, read from
// Status(). A promoted code must appear here, in error.v1.json and in Status() together;
// INTERNAL is the only code documented to answer 500, so an unmapped constant reaching the
// default branch fails for every other code.
var protocolStatusExpectations = map[string]int{
	CodeUnavailable:     http.StatusServiceUnavailable,
	CodeDenied:          http.StatusForbidden,
	CodeOffline:         http.StatusServiceUnavailable,
	CodeQuota:           http.StatusTooManyRequests,
	CodeTimeout:         http.StatusGatewayTimeout,
	CodeInvalidArgument: http.StatusBadRequest,
	CodeConflict:        http.StatusConflict,
	CodeStaleRevision:   http.StatusConflict,
	CodeIncompatible:    http.StatusUnprocessableEntity,
	CodeInternal:        http.StatusInternalServerError,
	CodeUnauthenticated: http.StatusUnauthorized,
	CodeForbidden:       http.StatusForbidden,
	CodeNotFound:        http.StatusNotFound,
	CodeCancelled:       499,
}

// TestProblemCodeVocabularyIsPromoted is the promotion half of the class (RR36-003): the parsed
// Code* set must equal the code enum of protocol/schemas/error.v1.json exactly, extra and missing
// both fail, and Status() must answer the pinned verdict for every code. A constant added without
// the protocol and Status steps is RR35-001's symptom through a new door — packages/client would
// flatten the unknown code to INTERNAL — and this test is the Go twin of what
// packages/protocol/test/schema-keywords.test.ts already pins for ERROR_CODES.
func TestProblemCodeVocabularyIsPromoted(t *testing.T) {
	root := repoRootForGate(t)
	allowed := declaredProblemCodes(t, filepath.Join(root, "internal", "httpx"))

	raw, err := os.ReadFile(filepath.Join(root, "protocol", "schemas", "error.v1.json"))
	if err != nil {
		t.Fatalf("read canonical error schema: %v", err)
	}
	var schema struct {
		Properties struct {
			Code struct {
				Enum []string `json:"enum"`
			} `json:"code"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatalf("parse protocol/schemas/error.v1.json: %v", err)
	}
	enum := schema.Properties.Code.Enum
	if len(enum) == 0 {
		t.Fatal("protocol/schemas/error.v1.json carries no code enum; the promotion pin cannot run")
	}

	inEnum, byValue := map[string]bool{}, map[string]bool{}
	for _, c := range enum {
		inEnum[c] = true
	}
	for _, v := range allowed {
		byValue[v] = true
	}
	for name, v := range allowed {
		if !inEnum[v] {
			t.Errorf("%s = %q is not in the code enum of protocol/schemas/error.v1.json; a new code is promoted by editing error.v1.json, ERROR_CODES, Status() and the table in this file together",
				name, v)
		}
	}
	for _, c := range enum {
		if !byValue[c] {
			t.Errorf("protocol code %q has no httpx.Code* constant", c)
		}
	}
	for _, c := range enum {
		want, ok := protocolStatusExpectations[c]
		if !ok {
			t.Errorf("protocol code %q has no pinned status expectation; add its Status() case and pin the verdict here", c)
			continue
		}
		if got := Status(c); got != want {
			t.Errorf("Status(%q) = %d, want %d; a protocol code must map explicitly, not through the 500 default", c, got, want)
		}
	}
}

// allowedList sorts the constant values for the failure message.
func allowedList(allowed map[string]string) []string {
	out := make([]string, 0, len(allowed))
	for v := range allowed {
		out = append(out, v)
	}
	sort.Strings(out)
	return out
}

// repoRootForGate returns the repository root of the running test, found by walking up to go.mod. A
// checkout with no go.mod above the working directory genuinely has no root, and only then is this
// skipped.
func repoRootForGate(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if st, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil && !st.IsDir() {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Skip("no go.mod above the test's working directory; the repository root is unknown")
		}
		dir = parent
	}
}

// declaredProblemCodes parses this package's sources for the Code* string constants and returns the
// set of their values keyed by constant name. Parsing (rather than restating the list here) means a
// promoted code widens the gate automatically and a deleted one narrows it. Both consumers pin the
// promotion: TestProblemCodesAreConstants rejects literals outside the set, and
// TestProblemCodeVocabularyIsPromoted requires the set to equal the error.v1.json enum exactly and
// every value to map explicitly in Status().
func declaredProblemCodes(t *testing.T, httpxDDir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	entries, err := os.ReadDir(httpxDDir)
	if err != nil {
		t.Fatal(err)
	}
	must := map[string]bool{"CodeInternal": false, "CodeConflict": false, "CodeUnavailable": false}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, filepath.Join(httpxDDir, e.Name()), nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", e.Name(), err)
		}
		for _, d := range f.Decls {
			gd, ok := d.(*ast.GenDecl)
			if !ok || gd.Tok != token.CONST {
				continue
			}
			for _, spec := range gd.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				// One value per name: a grouped `CodeX, CodeY = "A", "B"` would need the same
				// positional pairing and does not occur in this package.
				if !ok || len(vs.Names) != 1 || len(vs.Values) != 1 ||
					!strings.HasPrefix(vs.Names[0].Name, "Code") {
					continue
				}
				name := vs.Names[0].Name
				lit, ok := vs.Values[0].(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					continue
				}
				v, err := strconv.Unquote(lit.Value)
				if err != nil {
					t.Fatalf("%s: unquote %s: %v", e.Name(), lit.Value, err)
				}
				out[name] = v
				if _, want := must[name]; want {
					must[name] = true
				}
			}
		}
	}
	if len(out) == 0 {
		t.Fatalf("no Code* constants parsed from %s; the gate cannot run", httpxDDir)
	}
	for name, seen := range must {
		if !seen {
			t.Errorf("%s is not declared as a Code* constant in %s", name, httpxDDir)
		}
	}
	return out
}

// problemCodeLiterals parses one file and returns a "file:line: …" line for every Problem code that
// is written as a string literal instead of a Code* constant: the Code field of a Problem composite
// literal (keyed, or positional at index 0 of an unkeyed one), a `x.Code = "…"` assignment, and the
// first argument of an Errorf call from this package.
func problemCodeLiterals(rel, path string, allowed map[string]string) ([]string, error) {
	values := map[string]bool{}
	for _, v := range allowed {
		values[v] = true
	}
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, nil, 0)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", rel, err)
	}
	var bad []string
	check := func(pos token.Pos, got, what string) {
		if values[got] {
			return
		}
		bad = append(bad, rel+":"+strconv.Itoa(fset.Position(pos).Line)+
			": "+what+" = "+strconv.Quote(got)+", which is not a httpx.Code* constant value")
	}
	ast.Inspect(f, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.CompositeLit:
			if !isProblemType(x.Type) {
				return true
			}
			if len(x.Elts) > 0 {
				if _, keyed := x.Elts[0].(*ast.KeyValueExpr); !keyed {
					// Unkeyed literals follow the Problem field order (Code first), so
					// element 0 is the code (RR36-002).
					if lit, ok := x.Elts[0].(*ast.BasicLit); ok && lit.Kind == token.STRING {
						if v, err := strconv.Unquote(lit.Value); err == nil {
							check(x.Elts[0].Pos(), v, "Problem.Code (unkeyed literal)")
						}
					}
					return true
				}
			}
			for _, elt := range x.Elts {
				kv, ok := elt.(*ast.KeyValueExpr)
				if !ok {
					continue
				}
				key, ok := kv.Key.(*ast.Ident)
				if !ok || key.Name != "Code" {
					continue
				}
				if lit, ok := kv.Value.(*ast.BasicLit); ok && lit.Kind == token.STRING {
					if v, err := strconv.Unquote(lit.Value); err == nil {
						check(key.Pos(), v, "Problem.Code")
					}
				}
			}
		case *ast.AssignStmt:
			if x.Tok != token.ASSIGN {
				return true
			}
			// p.Code = "…" (RR36-002): a code written after construction is the same invention.
			// Positional pairing is exact because `=` requires equal operand counts.
			for i, lhs := range x.Lhs {
				if i >= len(x.Rhs) {
					continue
				}
				sel, ok := lhs.(*ast.SelectorExpr)
				if !ok || sel.Sel.Name != "Code" {
					continue
				}
				if lit, ok := x.Rhs[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
					if v, err := strconv.Unquote(lit.Value); err == nil {
						check(sel.Sel.Pos(), v, "Problem.Code assignment")
					}
				}
			}
		case *ast.CallExpr:
			if !isHTTPXErrorf(x.Fun) || len(x.Args) == 0 {
				return true
			}
			if lit, ok := x.Args[0].(*ast.BasicLit); ok && lit.Kind == token.STRING {
				if v, err := strconv.Unquote(lit.Value); err == nil {
					check(lit.Pos(), v, "httpx.Errorf code")
				}
			}
		}
		return true
	})
	return bad, nil
}

// isProblemType matches Problem{…} and httpx.Problem{…}.
func isProblemType(e ast.Expr) bool {
	switch t := e.(type) {
	case *ast.Ident:
		return t.Name == "Problem"
	case *ast.SelectorExpr:
		return t.Sel.Name == "Problem"
	}
	return false
}

// isHTTPXErrorf matches Errorf(…) inside this package and httpx.Errorf(…) elsewhere, and nothing
// else — fmt.Errorf in particular is an ordinary error builder.
func isHTTPXErrorf(e ast.Expr) bool {
	switch fn := e.(type) {
	case *ast.Ident:
		return fn.Name == "Errorf"
	case *ast.SelectorExpr:
		if fn.Sel.Name != "Errorf" {
			return false
		}
		pkg, ok := fn.X.(*ast.Ident)
		return ok && pkg.Name == "httpx"
	}
	return false
}
