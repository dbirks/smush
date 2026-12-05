package httpx

// Problem-code gate (RR35-001).
//
// packages/client/src/index.ts maps any code outside the closed protocol enum to INTERNAL, so a
// server that emits a code of its own invention teaches control-plane callers a false statement:
// they see INTERNAL where the server meant "approve this and resend". Every emission already used a
// Code* constant except one, and the protocol pin only compares error.v1.json to ERROR_CODES, so no
// other gate can see that class of mistake. This test enforces the claim the client comment makes:
// the code vocabulary of this repository is exactly the Code* constants below, so a new code has to
// be promoted (constant + error.v1.json + ERROR_CODES + Status + tests) instead of being typed into
// a handler.
//
// It reads the tree with go/ast rather than grepping, so `Code: "NOT_FOUND"` inside a comment or a
// string does not trip it and `httpx.Errorf("FOO", …)` does. fmt.Errorf and other packages' Errorf
// are ignored: only this package's constructor is a Problem builder.

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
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

	dir := filepath.Join(root, "internal")
	var checked int
	var bad []string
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
	// A gate that walked nothing would pass silently, which is the failure mode RR35-005 names.
	if checked == 0 {
		t.Fatalf("walked no non-test Go files under %s; the gate is not running", dir)
	}
	if len(bad) > 0 {
		sort.Strings(bad)
		t.Errorf("%d problem-code string literal(s) under internal/ are outside the Code* vocabulary "+
			"(%s); use the constant, or promote a new code through error.v1.json, ERROR_CODES, Status() "+
			"and a test:\n%s", len(bad), strings.Join(allowedList(allowed), ", "), strings.Join(bad, "\n"))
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
// promoted code widens the gate automatically and a deleted one narrows it. The result is checked to
// be the vocabulary Status() and the SDK already promise.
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
// is written as a string literal instead of a Code* constant: the `Code` field of a Problem composite
// literal, and the first argument of an Errorf call from this package.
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
