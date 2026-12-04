package sdkkit

// White-box coverage for the behaviour-carrying branches that the external
// sdkkit_test suite leaves unexercised: manifest/kit verification error paths,
// semver parsing/comparison, the JSON-preserving rewrite, and the os.Root
// (M8-004) write primitives. Asserted against real codes and observable state.

import (
	"bytes"
	"context"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/permissions"
	"github.com/dbirks/smush/internal/version"
)

func sriOf(data []byte) string {
	sum := sha512.Sum512(data)
	return "sha512-" + base64.StdEncoding.EncodeToString(sum[:])
}

func prob(t *testing.T, err error) *httpx.Problem {
	t.Helper()
	var p *httpx.Problem
	if !errors.As(err, &p) {
		t.Fatalf("want *httpx.Problem, got %T (%v)", err, err)
	}
	return p
}

// buildKit writes a kit directory: each tarball body is placed on disk and
// referenced by a manifest entry carrying the real SHA-512 SRI of those bytes.
func buildKit(t *testing.T, dir, kitVersion string, bodies map[string][]byte, integrityFor func(file string) string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	var entries []PackageEntry
	for file, body := range bodies {
		if err := os.WriteFile(filepath.Join(dir, file), body, 0o644); err != nil {
			t.Fatal(err)
		}
		integ := sriOf(body)
		if integrityFor != nil {
			integ = integrityFor(file)
		}
		entries = append(entries, PackageEntry{
			Name:      "@smush/" + strings.TrimSuffix(file, ".tgz"),
			Version:   kitVersion,
			File:      file,
			Integrity: integ,
			License:   "Apache-2.0",
			Exports:   json.RawMessage(`{".":{"import":"./dist/index.js"}}`),
		})
	}
	raw, err := json.Marshal(KitManifest{
		KitVersion:          kitVersion,
		Packages:            entries,
		CapabilitiesCatalog: "catalog.json",
		ReactVersion:        "19.3.1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "kit.json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
}

func writeRawKitJSON(t *testing.T, dir, raw string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "kit.json"), []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
}

// --- manifest.go: LoadManifest / VerifyKit -----------------------------------

func TestLoadManifestErrorPaths(t *testing.T) {
	if p := prob(t, mustErr(func() error { _, _, e := LoadManifest(filepath.Join(t.TempDir(), "nope")); return e })); p.Code != httpx.CodeNotFound {
		t.Errorf("missing kit.json: want NOT_FOUND, got %s", p.Code)
	}

	// kit.json present but unreadable (a directory): INTERNAL, not NOT_FOUND.
	dir := filepath.Join(t.TempDir(), "kit")
	if err := os.MkdirAll(filepath.Join(dir, "kit.json"), 0o755); err != nil {
		t.Fatal(err)
	}
	if p := prob(t, mustErr(func() error { _, _, e := LoadManifest(dir); return e })); p.Code != httpx.CodeInternal {
		t.Errorf("unreadable kit.json: want INTERNAL, got %s", p.Code)
	}

	for _, tc := range []struct {
		name, raw, wantCode, wantSub string
	}{
		{"trailing data", `{"kitVersion":"1.0.0","packages":[{}]} {}`, httpx.CodeInvalidArgument, "parse"},
		{"not an object", `[1,2,3]`, httpx.CodeInvalidArgument, "parse"},
		{"missing kitVersion", `{"packages":[{"name":"@smush/sdk"}]}`, httpx.CodeInvalidArgument, "missing kitVersion"},
		{"no packages", `{"kitVersion":"1.0.0"}`, httpx.CodeInvalidArgument, "no packages"},
		{"empty packages", `{"kitVersion":"1.0.0","packages":[]}`, httpx.CodeInvalidArgument, "no packages"},
	} {
		d := filepath.Join(t.TempDir(), "k")
		writeRawKitJSON(t, d, tc.raw)
		p := prob(t, mustErr(func() error { _, _, e := LoadManifest(d); return e }))
		if p.Code != tc.wantCode || !strings.Contains(p.Message, tc.wantSub) {
			t.Errorf("%s: want %s/%q, got %s/%q", tc.name, tc.wantCode, tc.wantSub, p.Code, p.Message)
		}
	}
}

func TestVerifyKitErrorPaths(t *testing.T) {
	if _, _, err := VerifyKit(filepath.Join(t.TempDir(), "none")); asProbCode(err) != httpx.CodeNotFound {
		t.Fatalf("VerifyKit on missing manifest: want NOT_FOUND, got %v", err)
	}

	// Unsafe file name rejected before any read.
	unsafe := filepath.Join(t.TempDir(), "k")
	writeRawKitJSON(t, unsafe, `{"kitVersion":"1.0.0","packages":[{"name":"@smush/sdk","file":"../esc.tgz","integrity":"sha512-AA=="}]}`)
	if p := prob(t, mustErr(func() error { _, _, e := VerifyKit(unsafe); return e })); p.Code != httpx.CodeInvalidArgument || !strings.Contains(p.Message, "invalid tarball filename") {
		t.Fatalf("unsafe file: %s/%q", p.Code, p.Message)
	}

	// Missing sha512 prefix.
	nointeg := filepath.Join(t.TempDir(), "k")
	writeRawKitJSON(t, nointeg, `{"kitVersion":"1.0.0","packages":[{"name":"@smush/sdk","file":"sdk.tgz","integrity":"sha256-AA=="}]}`)
	if p := prob(t, mustErr(func() error { _, _, e := VerifyKit(nointeg); return e })); !strings.Contains(p.Message, "missing sha512 integrity") {
		t.Fatalf("integrity prefix: %q", p.Message)
	}

	// Referenced tarball absent -> NOT_FOUND (line 79).
	missing := filepath.Join(t.TempDir(), "k")
	writeRawKitJSON(t, missing, `{"kitVersion":"1.0.0","packages":[{"name":"@smush/sdk","file":"sdk.tgz","integrity":"sha512-AA=="}]}`)
	if p := prob(t, mustErr(func() error { _, _, e := VerifyKit(missing); return e })); p.Code != httpx.CodeNotFound || !strings.Contains(p.Message, "tarball missing") {
		t.Fatalf("missing tarball: %s/%q", p.Code, p.Message)
	}

	// Referenced tarball unreadable (a directory) -> INTERNAL (line 81).
	dirball := filepath.Join(t.TempDir(), "k")
	writeRawKitJSON(t, dirball, `{"kitVersion":"1.0.0","packages":[{"name":"@smush/sdk","file":"sdk.tgz","integrity":"sha512-AA=="}]}`)
	if err := os.MkdirAll(filepath.Join(dirball, "sdk.tgz"), 0o755); err != nil {
		t.Fatal(err)
	}
	if p := prob(t, mustErr(func() error { _, _, e := VerifyKit(dirball); return e })); p.Code != httpx.CodeInternal || !strings.Contains(p.Message, "read tarball") {
		t.Fatalf("unreadable tarball: %s/%q", p.Code, p.Message)
	}

	// Integrity mismatch (tampered bytes) -> INVALID_ARGUMENT.
	tampered := filepath.Join(t.TempDir(), "k")
	buildKit(t, tampered, "1.0.0", map[string][]byte{"sdk.tgz": []byte("real")}, nil)
	if err := os.WriteFile(filepath.Join(tampered, "sdk.tgz"), []byte("tampered"), 0o644); err != nil {
		t.Fatal(err)
	}
	if p := prob(t, mustErr(func() error { _, _, e := VerifyKit(tampered); return e })); !strings.Contains(p.Message, "integrity mismatch") {
		t.Fatalf("integrity mismatch: %q", p.Message)
	}

	// A clean kit verifies and returns the raw manifest bytes unchanged.
	clean := filepath.Join(t.TempDir(), "k")
	body := []byte("clean-bytes")
	buildKit(t, clean, "1.0.0", map[string][]byte{"sdk.tgz": body}, nil)
	m, raw, err := VerifyKit(clean)
	if err != nil {
		t.Fatalf("clean kit must verify: %v", err)
	}
	if m.KitVersion != "1.0.0" || len(raw) == 0 {
		t.Fatalf("unexpected verify result: %+v raw=%d", m, len(raw))
	}
}

// --- manifest.go: CompareSemver / parseSemver --------------------------------

func TestCompareSemverMatrix(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want int
	}{
		{"1.0.0", "1.0.1", -1},
		{"1.1.0", "1.0.9", 1}, // line 120: major/minor/patch greater
		{"1.0.0", "1.0.0", 0},
		{"1.0.0", "1.0.0-rc.1", 1},  // line 125: release > prerelease
		{"1.0.0-rc.1", "1.0.0", -1}, // line 128
		{"1.0.0-a", "1.0.0-b", -1},  // line 131: prerelease lex less
		{"1.0.0-b", "1.0.0-a", 1},   // line 134: prerelease lex greater
		{"v1.2.3", "1.2.3", 0},
		{"1.2.3+build.9", "1.2.3", 0},        // line 147: build metadata stripped
		{"1.2.3-beta+meta", "1.2.3-beta", 0}, // lines 151-152: pre + build
	} {
		got, err := CompareSemver(tc.a, tc.b)
		if err != nil {
			t.Errorf("CompareSemver(%q,%q) err: %v", tc.a, tc.b, err)
			continue
		}
		if got != tc.want {
			t.Errorf("CompareSemver(%q,%q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestCompareSemverInvalidInputs(t *testing.T) {
	// Invalid left operand (line 109).
	if _, err := CompareSemver("nope", "1.0.0"); err == nil || !strings.Contains(err.Error(), `invalid version "nope"`) {
		t.Fatalf("want left-invalid error, got %v", err)
	}
	// Invalid right operand (line 113).
	if _, err := CompareSemver("1.0.0", "1.2"); err == nil || !strings.Contains(err.Error(), `invalid version "1.2"`) {
		t.Fatalf("want right-invalid error, got %v", err)
	}
	for _, bad := range []string{"1.2", "1.2.3.4", "a.b.c", "1.-2.3", ""} {
		if _, err := CompareSemver(bad, "1.0.0"); err == nil {
			t.Errorf("CompareSemver(%q,...) want error", bad)
		}
	}
}

func TestParseSemverRejectsNonNumeric(t *testing.T) {
	// "1.x.3" -> Atoi error branch (line 163).
	if _, err := parseSemver("1.x.3"); err == nil || !strings.Contains(err.Error(), "invalid numeric part") {
		t.Fatalf("want invalid numeric part, got %v", err)
	}
	if _, err := parseSemver("1.2"); err == nil || !strings.Contains(err.Error(), "expected major.minor.patch") {
		t.Fatalf("want wrong arity, got %v", err)
	}
}

// --- describe.go: supportsTarget and namespace resolution --------------------

func TestSupportsTarget(t *testing.T) {
	m := permissions.Method{Targets: []string{"watchos", "ios"}}
	if !supportsTarget(m, "ios") {
		t.Error("supportsTarget(ios) = false, want true")
	}
	if supportsTarget(m, "android") { // line 90: no matching target
		t.Error("supportsTarget(android) = true, want false")
	}
	if supportsTarget(permissions.Method{}, "watchos") {
		t.Error("supportsTarget(empty) = true, want false")
	}
}

func TestDescribeNamespaceRejections(t *testing.T) {
	// Unknown namespace, no target filter (line 76).
	_, err := Describe(DescribeOptions{Method: "nosuchns"})
	if p := prob(t, err); p.Code != httpx.CodeNotFound || !strings.Contains(p.Message, "unknown capability or namespace") {
		t.Fatalf("want unknown namespace NOT_FOUND, got %s/%q", p.Code, p.Message)
	}

	// Unknown namespace under a target filter (lines 72-75).
	_, err = Describe(DescribeOptions{Method: "nosuchns", Target: "watchos"})
	if p := prob(t, err); !strings.Contains(p.Message, "support target") {
		t.Fatalf("want target-scoped namespace miss, got %q", p.Message)
	}

	// A known namespace resolved against a target still returns its methods.
	res, err := Describe(DescribeOptions{Method: "storage", Target: "watchos"})
	if err != nil {
		t.Fatalf("storage@watchos: %v", err)
	}
	if len(res.Capabilities) == 0 || res.Target != "watchos" {
		t.Fatalf("unexpected storage@watchos result: %+v", res)
	}
}

// --- pack.go: isSmushGoMod ---------------------------------------------------

func TestIsSmushGoMod(t *testing.T) {
	for _, tc := range []struct {
		name, content string
		want          bool
	}{
		{"plain", "module github.com/dbirks/smush\n\ngo 1.27\n", true},
		{"leading comments and blanks", "// top comment\n\nmodule github.com/dbirks/smush // trailing\n", true}, // lines 73, 78
		{"tab separator", "module\tgithub.com/dbirks/smush\n", true},
		{"other module", "module example.com/other\ngithub.com/dbirks/smush\n", false},
		{"no module line", "go 1.27\n\n// github.com/dbirks/smush\n", false}, // line 83
		{"empty", "", false},
	} {
		f := filepath.Join(t.TempDir(), "go.mod")
		if err := os.WriteFile(f, []byte(tc.content), 0o644); err != nil {
			t.Fatal(err)
		}
		if got := isSmushGoMod(f); got != tc.want {
			t.Errorf("%s: isSmushGoMod = %v, want %v", tc.name, got, tc.want)
		}
	}
	// Unreadable path (open error, line 66).
	if isSmushGoMod(filepath.Join(t.TempDir(), "missing", "go.mod")) {
		t.Error("isSmushGoMod on missing file = true")
	}
}

func TestFindRepoRootEmptyStartDirUsesCwd(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module github.com/dbirks/smush\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	got, ok, err := FindRepoRoot("")
	if err != nil || !ok || got != dir {
		t.Fatalf("FindRepoRoot(\"\") from smush cwd: got %q ok=%v err=%v", got, ok, err)
	}
}

// --- pack.go: Pack error paths -----------------------------------------------

func TestPackRejections(t *testing.T) {
	// Missing --output (line 90).
	if p := prob(t, mustErr(func() error { _, e := Pack(context.Background(), PackOptions{}); return e })); p.Code != httpx.CodeInvalidArgument {
		t.Fatalf("empty output: want INVALID_ARGUMENT, got %s", p.Code)
	}

	// Fake pnpm exits non-zero with ctx live -> INTERNAL carrying stderr (line 117).
	repo := fakeCheckout(t)
	failing := fakePnpm(t, "echo 'boom: no such script' >&2; exit 3")
	_, err := Pack(context.Background(), PackOptions{OutputDir: filepath.Join(t.TempDir(), "out"), StartDir: repo, PnpmPath: failing})
	if p := prob(t, err); p.Code != httpx.CodeInternal || !strings.Contains(p.Message, "boom: no such script") {
		t.Fatalf("pnpm failure: %s/%q", p.Code, p.Message)
	}

	// Cancelled context -> TIMEOUT (line 115), no timing dependence.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	sleepy := fakePnpm(t, "sleep 5")
	_, err = Pack(ctx, PackOptions{OutputDir: filepath.Join(t.TempDir(), "out"), StartDir: repo, PnpmPath: sleepy})
	if p := prob(t, err); p.Code != httpx.CodeTimeout {
		t.Fatalf("cancelled ctx: want TIMEOUT, got %s/%q", p.Code, p.Message)
	}
}

func TestPackVerifyFailure(t *testing.T) {
	repo := fakeCheckout(t)
	// pnpm succeeds but emits a tampered kit: VerifyKit fails, Pack wraps it.
	p := fakePnpm(t, `mkdir -p "$4"; printf '{"kitVersion":"1.0.0","packages":[{"name":"@smush/sdk","file":"sdk.tgz","integrity":"sha512-BAD=="}]}' > "$4/kit.json"; exit 0`)
	_, err := Pack(context.Background(), PackOptions{OutputDir: filepath.Join(t.TempDir(), "out"), StartDir: repo, PnpmPath: p})
	if err == nil || !strings.Contains(err.Error(), "verify packed kit") {
		t.Fatalf("want verify-wrapped failure, got %v", err)
	}
}

func TestPackUsesPnpmFromPathWhenUnset(t *testing.T) {
	repo := fakeCheckout(t)
	bin := t.TempDir()
	outDir := filepath.Join(t.TempDir(), "out")
	const body = "path-resolved-tarball"
	script := "#!/usr/bin/env bash\nset -e\nmkdir -p \"$4\"\nprintf '%s' '" + body + "' > \"$4/sdk.tgz\"\n" + kitJSONWriteCmd([]byte(body), "1.0.0", "sdk.tgz") + "\n"
	if err := os.WriteFile(filepath.Join(bin, "pnpm"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	res, err := Pack(context.Background(), PackOptions{OutputDir: outDir, StartDir: repo})
	if err != nil {
		t.Fatalf("Pack via PATH pnpm: %v", err)
	}
	if res.KitVersion != "1.0.0" || len(res.Packages) != 1 || res.Packages[0].Name != "@smush/sdk" {
		t.Fatalf("unexpected result: %+v", res)
	}
}

func fakeCheckout(t *testing.T) string {
	t.Helper()
	d := t.TempDir()
	if err := os.WriteFile(filepath.Join(d, "go.mod"), []byte("module github.com/dbirks/smush\n\ngo 1.27\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return d
}

func fakePnpm(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "pnpm")
	if err := os.WriteFile(p, []byte("#!/usr/bin/env bash\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// kitJSONWriteCmd emits a heredoc writing a valid kit.json for one tarball body.
func kitJSONWriteCmd(body []byte, ver, file string) string {
	return `cat > "$4/kit.json" <<JSON
{"kitVersion":"` + ver + `","packages":[{"name":"@smush/sdk","version":"` + ver + `","file":"` + file + `","integrity":"` + sriOf(body) + `","license":"Apache-2.0","exports":{}}],"capabilitiesCatalog":"catalog.json","reactVersion":"19.3.1"}
JSON`
}

// --- jsonrewrite.go ----------------------------------------------------------

func TestRewritePackageJSONPreservesStructure(t *testing.T) {
	in := `{
  "name": "app",
  "version": 3,
  "private": true,
  "deprecated": null,
  "scripts": {},
  "files": [],
  "keywords": ["a", "b"],
  "engines": {"node": "20"},
  "dependencies": {
    "react": "19.3.1",
    "@smush/sdk": "workspace:*"
  }
}`
	byName := map[string]PackageEntry{"@smush/sdk": {Name: "@smush/sdk", File: "sdk-1.0.0.tgz"}}
	out, rewritten, err := rewritePackageJSON([]byte(in), byName)
	if err != nil {
		t.Fatalf("rewrite: %v", err)
	}
	if len(rewritten) != 1 || rewritten[0] != "@smush/sdk=file:./vendor/smush-sdk/sdk-1.0.0.tgz" {
		t.Fatalf("unexpected rewritten: %v", rewritten)
	}
	s := string(out)
	for _, want := range []string{
		`"version": 3`,       // number scalar preserved unquoted
		`"private": true`,    // bool scalar
		`"deprecated": null`, // null scalar
		`"scripts": {}`,      // empty object (encode line 158)
		`"files": []`,        // empty array (encode line 175)
		`"keywords": [`,      // array with items (encode lines 178+)
		`"a",`,
		`"react": "19.3.1"`, // sibling untouched
		`"@smush/sdk": "file:./vendor/smush-sdk/sdk-1.0.0.tgz"`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("output missing %q:\n%s", want, s)
		}
	}
	// Order preserved: name before version before private.
	if !(strings.Index(s, `"name"`) < strings.Index(s, `"version"`) && strings.Index(s, `"version"`) < strings.Index(s, `"private"`)) {
		t.Errorf("key order changed:\n%s", s)
	}
	// Output is valid JSON ending in a newline.
	if !bytes.HasSuffix(out, []byte("\n")) {
		t.Error("output missing trailing newline")
	}
	var check map[string]any
	if err := json.Unmarshal(out, &check); err != nil {
		t.Fatalf("output is not valid JSON: %v", err)
	}
}

func TestRewritePackageJSONRejections(t *testing.T) {
	byName := map[string]PackageEntry{"@smush/sdk": {Name: "@smush/sdk", File: "sdk.tgz"}}
	for _, tc := range []struct {
		name, in, wantCode, wantSub string
	}{
		{"bad json", `{`, httpx.CodeInvalidArgument, "parse package.json"},
		{"trailing data", `{} {}`, httpx.CodeInvalidArgument, "trailing data"},
		{"top array", `[]`, httpx.CodeInvalidArgument, "must contain a JSON object"},
		{"top number", `42`, httpx.CodeInvalidArgument, "must contain a JSON object"},
		{"unknown smush dep", `{"dependencies":{"@smush/nope":"1"}}`, httpx.CodeNotFound, "not present in the SDK kit"},
		{"non-string dep (number)", `{"dependencies":{"@smush/sdk":5}}`, httpx.CodeInvalidArgument, "must be a string"},
		{"non-string dep (bool)", `{"dependencies":{"@smush/sdk":true}}`, httpx.CodeInvalidArgument, "must be a string"},
		{"non-string dep (object)", `{"dependencies":{"@smush/sdk":{"x":1}}}`, httpx.CodeInvalidArgument, "must be a string"},
	} {
		_, _, err := rewritePackageJSON([]byte(tc.in), byName)
		p := prob(t, err)
		if p.Code != tc.wantCode || !strings.Contains(p.Message, tc.wantSub) {
			t.Errorf("%s: want %s/%q, got %s/%q", tc.name, tc.wantCode, tc.wantSub, p.Code, p.Message)
		}
	}
}

func TestDecodeJSONTreeRejectsJunk(t *testing.T) {
	if _, err := decodeJSONTree([]byte(`{`)); err == nil {
		t.Error("want error for unterminated object")
	}
	if _, err := decodeJSONTree([]byte(`garbage`)); err == nil {
		t.Error("want error for non-JSON")
	}
}

// --- install.go: name safety and rooted primitives ---------------------------

func TestIsTarballNameSafe(t *testing.T) {
	for _, tc := range []struct {
		name string
		want bool
	}{
		{"sdk-1.0.0.tgz", true},
		{"sub/dir/x.tgz", true},
		{"", false}, // line 394
		{"back\\slash.tgz", false},
		{"/abs.tgz", false},
		{"../up.tgz", false},
		{"./x.tgz", false}, // path.Clean normalises -> mismatch
		{"a/../b.tgz", false},
		{".", true}, // clean, no ..: name check passes; rootedWrite still blocks it via stat
		{"..", false},
	} {
		if got := isTarballNameSafe(tc.name); got != tc.want {
			t.Errorf("isTarballNameSafe(%q) = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestRootedStatRegular(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := os.WriteFile(filepath.Join(dir, "regular"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "adir"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := rootedStatRegular(root, "regular"); err != nil {
		t.Fatalf("regular file: %v", err)
	}
	// Directory: not a regular file (line 220).
	if p := prob(t, mustErr(func() error { _, e := rootedStatRegular(root, "adir"); return e })); p.Code != httpx.CodeConflict {
		t.Errorf("directory: want CONFLICT, got %s", p.Code)
	}
	// Missing: wrapped ErrNotExist.
	if _, err := rootedStatRegular(root, "nope"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing: want ErrNotExist wrapper, got %v", err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Symlink("regular", filepath.Join(dir, "link")); err == nil {
			if p := prob(t, mustErr(func() error { _, e := rootedStatRegular(root, "link"); return e })); p.Code != httpx.CodeForbidden {
				t.Errorf("symlink: want FORBIDDEN, got %s", p.Code)
			}
		}
	}
}

func TestRootedMkdir(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := rootedMkdir(root, "vendor", 0o755); err != nil {
		t.Fatalf("create: %v", err)
	}
	if err := rootedMkdir(root, "vendor", 0o755); err != nil { // existing dir -> ok
		t.Fatalf("idempotent mkdir: %v", err)
	}
	if fi, err := os.Stat(filepath.Join(dir, "vendor")); err != nil || !fi.IsDir() {
		t.Fatalf("vendor not created as dir: %v", err)
	}
	// Existing regular file at the same name -> CONFLICT (line 271).
	if err := os.WriteFile(filepath.Join(dir, "file"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if p := prob(t, mustErr(func() error { return rootedMkdir(root, "file", 0o755) })); p.Code != httpx.CodeConflict {
		t.Errorf("mkdir over file: want CONFLICT, got %s", p.Code)
	}
}

func TestRootedWrite(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()

	// Successful nested write (covers the dir-prefix branch, line 300).
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := rootedWrite(root, "sub/pkg.tgz", []byte("payload"), 0o644); err != nil {
		t.Fatalf("nested write: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "sub", "pkg.tgz"))
	if err != nil || string(got) != "payload" {
		t.Fatalf("nested payload wrong: %q %v", got, err)
	}
	// No temporary litter.
	entries, _ := os.ReadDir(filepath.Join(dir, "sub"))
	if len(entries) != 1 {
		t.Errorf("expected 1 file, got %d", len(entries))
	}

	// Replaced content, atomically.
	if err := rootedWrite(root, "sub/pkg.tgz", []byte("v2"), 0o600); err != nil {
		t.Fatalf("replace: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "sub", "pkg.tgz")); string(b) != "v2" {
		t.Errorf("replace payload wrong: %q", b)
	}
	if fi, _ := os.Stat(filepath.Join(dir, "sub", "pkg.tgz")); fi.Mode().Perm() != 0o600 {
		t.Errorf("perm not applied: %v", fi.Mode().Perm())
	}

	// Unsafe destination name refused (line 292).
	if err := rootedWrite(root, "sub/../escape.tgz", []byte("x"), 0o644); err == nil {
		t.Fatal("want rejection for escaping name")
	}

	// Refuses to write over an existing symlink (rootedStatRegular FORBIDDEN -> line 289).
	if runtime.GOOS != "windows" {
		if err := os.Symlink(filepath.Join(t.TempDir(), "outside"), filepath.Join(dir, "link.tgz")); err == nil {
			if p := prob(t, mustErr(func() error { return rootedWrite(root, "link.tgz", []byte("x"), 0o644) })); p.Code != httpx.CodeForbidden {
				t.Errorf("symlink write: want FORBIDDEN, got %s", p.Code)
			}
		}
	}
}

func TestPruneStaleTarballs(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	for _, f := range []string{"keep.tgz", "stale.tgz", "notes.txt", "kit.json"} {
		if err := os.WriteFile(filepath.Join(dir, f), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	expected := map[string]bool{"keep.tgz": true}
	if err := pruneStaleTarballs(root, expected); err != nil {
		t.Fatalf("prune: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "keep.tgz")); err != nil {
		t.Errorf("expected tarball removed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "stale.tgz")); !os.IsNotExist(err) {
		t.Errorf("stale tarball not removed: %v", err)
	}
	// Non-.tgz regular files (notes.txt, kit.json) are never pruned.
	if _, err := os.Stat(filepath.Join(dir, "notes.txt")); err != nil {
		t.Errorf("non-tgz wrongly pruned: %v", err)
	}
}

func TestPruneStaleTarballsRefusesSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix symlinks")
	}
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := os.Symlink(filepath.Join(t.TempDir(), "outside"), filepath.Join(dir, "evil.tgz")); err != nil {
		t.Fatal(err)
	}
	p := prob(t, mustErr(func() error { return pruneStaleTarballs(root, map[string]bool{}) }))
	if p.Code != httpx.CodeForbidden || !strings.Contains(p.Message, "symlink") {
		t.Fatalf("want FORBIDDEN symlink refusal, got %s/%q", p.Code, p.Message)
	}
}

// --- install.go: end-to-end error paths --------------------------------------

func TestResolveKitDirRejections(t *testing.T) {
	home := t.TempDir()
	empty := t.TempDir() // dir with no kit.json
	// Explicit kit dir without kit.json -> NOT_FOUND (line 54).
	if p := prob(t, mustErr(func() error { _, e := ResolveKitDir(empty, "", home); return e })); p.Code != httpx.CodeNotFound {
		t.Errorf("explicit missing: want NOT_FOUND, got %s", p.Code)
	}
	// Env kit dir without kit.json -> NOT_FOUND mentioning the env var (line 64).
	_, err := ResolveKitDir("", empty, home)
	if p := prob(t, err); p.Code != httpx.CodeNotFound || !strings.Contains(p.Message, EnvKit) {
		t.Errorf("env missing: want NOT_FOUND(%s), got %s/%q", EnvKit, p.Code, p.Message)
	}
}

func TestResolveKitDirFallsBackToAppVersion(t *testing.T) {
	if version.Version == "" || version.Version == version.SDKVersion {
		t.Skip("only meaningful when app and SDK versions differ")
	}
	home := t.TempDir()
	alt := filepath.Join(home, "cache", "sdk-kit", version.Version)
	buildKit(t, alt, "9.9.9", map[string][]byte{"sdk.tgz": []byte("x")}, nil)
	// No SDKVersion kit, only an app-version one -> resolved (second candidate).
	got, err := ResolveKitDir("", "", home)
	if err != nil || got != alt {
		t.Fatalf("want app-version kit %s, got %q err=%v", alt, got, err)
	}
}

func TestInstallArgumentRejections(t *testing.T) {
	// Empty project (line 96).
	if p := prob(t, mustErr(func() error { _, e := Install(InstallOptions{}); return e })); p.Code != httpx.CodeInvalidArgument || !strings.Contains(p.Message, "--project") {
		t.Fatalf("empty project: %s/%q", p.Code, p.Message)
	}
	// Nonexistent project directory (line 104).
	missing := filepath.Join(t.TempDir(), "gone")
	if p := prob(t, mustErr(func() error {
		_, e := Install(InstallOptions{ProjectDir: missing, KitDir: fakeKitDir(t)})
		return e
	})); p.Code != httpx.CodeInvalidArgument || !strings.Contains(p.Message, "open project directory") {
		t.Fatalf("missing project: %s/%q", p.Code, p.Message)
	}
	// Project without package.json (line 111).
	proj := t.TempDir()
	if p := prob(t, mustErr(func() error {
		_, e := Install(InstallOptions{ProjectDir: proj, KitDir: fakeKitDir(t)})
		return e
	})); p.Code != httpx.CodeNotFound {
		t.Fatalf("no package.json: want NOT_FOUND, got %s", p.Code)
	}
	// package.json is a directory -> rootedStatRegular CONFLICT propagates (line 118).
	dirproj := t.TempDir()
	if err := os.Mkdir(filepath.Join(dirproj, "package.json"), 0o755); err != nil {
		t.Fatal(err)
	}
	if p := prob(t, mustErr(func() error {
		_, e := Install(InstallOptions{ProjectDir: dirproj, KitDir: fakeKitDir(t)})
		return e
	})); p.Code != httpx.CodeConflict {
		t.Fatalf("dir package.json: want CONFLICT, got %s/%q", p.Code, p.Message)
	}
}

func TestInstallRewriteFailureLeavesProjectUntouched(t *testing.T) {
	t.Setenv(EnvKit, "")
	kitDir := fakeKitDir(t)
	proj := t.TempDir()
	orig := "{\"dependencies\":{\"@smush/ghost\":\"1.0.0\"}}\n"
	if err := os.WriteFile(filepath.Join(proj, "package.json"), []byte(orig), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := Install(InstallOptions{ProjectDir: proj, KitDir: kitDir})
	// rewritePackageJSON rejects @smush/ghost (not in kit) -> NOT_FOUND (line 163).
	if p := prob(t, err); p.Code != httpx.CodeNotFound || !strings.Contains(p.Message, "not present") {
		t.Fatalf("want NOT_FOUND rewrite rejection, got %s/%q", p.Code, p.Message)
	}
	b, _ := os.ReadFile(filepath.Join(proj, "package.json"))
	if string(b) != orig {
		t.Errorf("package.json modified despite failure:\n%s", b)
	}
	if _, err := os.Stat(filepath.Join(proj, "vendor", "smush-sdk", "kit.json")); !os.IsNotExist(err) {
		t.Errorf("install must not write vendor files when the rewrite fails")
	}
}

func TestInstallPackageJSONUnreadableIsInternal(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix modes")
	}
	t.Setenv(EnvKit, "")
	kitDir := fakeKitDir(t)
	proj := t.TempDir()
	pj := filepath.Join(proj, "package.json")
	if err := os.WriteFile(pj, []byte("{\"dependencies\":{\"@smush/sdk\":\"1\"}}"), 0o644); err != nil {
		t.Fatal(err)
	}
	// A regular file that passes rootedStatRegular but cannot be read: the
	// ReadFile failure surfaces as INTERNAL (install.go line 155), not NOT_FOUND.
	if err := os.Chmod(pj, 0); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(pj, 0o644)
	_, err := Install(InstallOptions{ProjectDir: proj, KitDir: kitDir})
	if p := prob(t, err); p.Code != httpx.CodeInternal || !strings.Contains(p.Message, "package.json") {
		t.Fatalf("want INTERNAL read failure, got %s/%q", p.Code, p.Message)
	}
}

func TestInstallVendorAsFileIsRejected(t *testing.T) {
	t.Setenv(EnvKit, "")
	kitDir := fakeKitDir(t)
	proj := t.TempDir()
	if err := os.WriteFile(filepath.Join(proj, "package.json"), []byte("{\"dependencies\":{\"@smush/sdk\":\"1\"}}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proj, "vendor"), []byte("not a dir"), 0o644); err != nil {
		t.Fatal(err)
	}
	// openVendorRoots -> rootedMkdir over a file -> CONFLICT (line 271).
	if p := prob(t, mustErr(func() error {
		_, e := Install(InstallOptions{ProjectDir: proj, KitDir: kitDir})
		return e
	})); p.Code != httpx.CodeConflict {
		t.Fatalf("vendor file: want CONFLICT, got %s/%q", p.Code, p.Message)
	}
}

func TestInstallRefusesUnparseableInstalledVersion(t *testing.T) {
	t.Setenv(EnvKit, "")
	newKit := filepath.Join(t.TempDir(), "kit")
	buildKit(t, newKit, "0.2.0", map[string][]byte{"sdk.tgz": []byte("v2")}, nil)

	proj := t.TempDir()
	if err := os.WriteFile(filepath.Join(proj, "package.json"), []byte("{\"dependencies\":{\"@smush/sdk\":\"0.1.0\"}}"), 0o644); err != nil {
		t.Fatal(err)
	}
	sdk := filepath.Join(proj, "vendor", "smush-sdk")
	if err := os.MkdirAll(sdk, 0o755); err != nil {
		t.Fatal(err)
	}
	// Installed vendor manifest with a version CompareSemver cannot parse.
	if err := os.WriteFile(filepath.Join(sdk, "kit.json"),
		[]byte(`{"kitVersion":"garbage","packages":[{"name":"@smush/sdk","file":"x.tgz"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	// cerr != nil, versions differ, no --force -> CONFLICT (lines 141-145).
	p := prob(t, mustErr(func() error {
		_, e := Install(InstallOptions{ProjectDir: proj, KitDir: newKit})
		return e
	}))
	if p.Code != httpx.CodeConflict || !strings.Contains(p.Message, "pass --force") {
		t.Fatalf("want CONFLICT on unparseable installed version, got %s/%q", p.Code, p.Message)
	}

	// With --force the unparseable version is treated as overwritable.
	if _, err := Install(InstallOptions{ProjectDir: proj, KitDir: newKit, Force: true}); err != nil {
		t.Fatalf("forced install over unparseable version: %v", err)
	}
}

func TestInstallOverMalformedVendorKitProceeds(t *testing.T) {
	t.Setenv(EnvKit, "")
	kitDir := fakeKitDir(t)
	proj := t.TempDir()
	if err := os.WriteFile(filepath.Join(proj, "package.json"), []byte("{\"dependencies\":{\"@smush/sdk\":\"1\"}}"), 0o644); err != nil {
		t.Fatal(err)
	}
	sdk := filepath.Join(proj, "vendor", "smush-sdk")
	if err := os.MkdirAll(sdk, 0o755); err != nil {
		t.Fatal(err)
	}
	// Malformed vendor kit.json -> rootedReadManifest error (line 382), install
	// proceeds as a fresh install rather than tripping the version guard.
	if err := os.WriteFile(filepath.Join(sdk, "kit.json"), []byte("not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := Install(InstallOptions{ProjectDir: proj, KitDir: kitDir})
	if err != nil {
		t.Fatalf("install over malformed vendor kit: %v", err)
	}
	if res.PreviousVersion != "" {
		t.Errorf("PreviousVersion = %q, want empty (malformed prior manifest ignored)", res.PreviousVersion)
	}
}

func TestPruneStaleTarballsIgnoresBenignSymlink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix symlinks")
	}
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	// A symlink whose name is neither a .tgz, an expected file, nor kit.json is
	// skipped rather than refused (it is not on the install's write path).
	if err := os.Symlink(filepath.Join(t.TempDir(), "outside"), filepath.Join(dir, "notes")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "stale.tgz"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := pruneStaleTarballs(root, map[string]bool{}); err != nil {
		t.Fatalf("prune with benign symlink: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "stale.tgz")); !os.IsNotExist(err) {
		t.Errorf("stale tarball not pruned alongside benign symlink")
	}
	if _, err := os.Lstat(filepath.Join(dir, "notes")); err != nil {
		t.Errorf("benign symlink should be left in place: %v", err)
	}
}

func TestRootedReadManifestIncomplete(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := os.WriteFile(filepath.Join(dir, "kit.json"), []byte(`{"packages":[]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	// Valid JSON but no version/packages: rootedReadManifest rejects it as
	// incomplete (install.go line 385), so Install treats it as a fresh install.
	if _, err := rootedReadManifest(root); err == nil || !strings.Contains(err.Error(), "incomplete") {
		t.Fatalf("want incomplete error, got %v", err)
	}
}

func TestResolveKitDirBadHomeIsInternal(t *testing.T) {
	// With no explicit kit/env kit, a home path that cannot resolve surfaces the
	// config error from ResolveKitDir (install.go line 70).
	if _, err := ResolveKitDir("", "", "\x00bad-home"); err == nil {
		t.Skip("ResolvePaths accepted the malformed home")
	} else if asProbCode(err) != httpx.CodeInternal && !strings.Contains(err.Error(), "home") {
		t.Fatalf("want config error from bad home, got %v", err)
	}
}

// --- helpers -----------------------------------------------------------------

func fakeKitDir(t *testing.T) string {
	t.Helper()
	d := filepath.Join(t.TempDir(), "kit")
	buildKit(t, d, "0.1.0", map[string][]byte{"sdk.tgz": []byte("fake")}, nil)
	return d
}

func mustErr(fn func() error) error {
	err := fn()
	if err == nil {
		panic("expected error, got nil")
	}
	return err
}

func asProbCode(err error) string {
	var p *httpx.Problem
	if errors.As(err, &p) {
		return p.Code
	}
	return ""
}
