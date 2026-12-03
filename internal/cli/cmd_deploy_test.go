package cli

import (
	"bytes"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Tests for the release-build defaults (docs/research/bundle-size.md §5.1):
// `smush deploy` minifies, `smush build` does not unless asked, and both report
// the size of what they produced (§5.2).

// writeFile writes rel under dir, creating parent directories.
func writeFile(t *testing.T, dir, rel, content string) {
	t.Helper()
	full := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// fillerSource returns app source with enough repeated structure that
// minification has something to remove.
func fillerSource(repeats int) string {
	var sb strings.Builder
	sb.WriteString("const state: { count: number } = { count: 0 };\n")
	for i := 0; i < repeats; i++ {
		sb.WriteString(fmt.Sprintf("export function step%03d(): number { state.count = state.count + %d; return state.count; }\n", i, i+1))
	}
	sb.WriteString("export default { step000 };\n")
	return sb.String()
}

// guestProject writes a script-kind project with a hand-installed
// @smush/runtime stand-in, so the bundle carries globalThis.__smushApp and the
// guest boundary (ARCHITECTURE §6.1) without an SDK kit.
func guestProject(t *testing.T, source string) string {
	t.Helper()
	t.Setenv("SMUSH_BUILD_SKIP_FROZEN_INSTALL", "1")
	dir := t.TempDir()
	writeFile(t, dir, "smush.toml", `schema = 1
id = "com.example.guest"
name = "Guest"
entry = "src/main.ts"
entry_kind = "script"
targets = ["watchos", "ios", "android", "preview"]
`)
	writeFile(t, dir, "package.json", `{"name":"guest","version":"0.0.0","dependencies":{"@smush/runtime":"0.1.0"}}`)
	writeFile(t, dir, "pnpm-lock.yaml", `lockfileVersion: '9.0'

importers:

  .:
    dependencies:
      '@smush/runtime':
        specifier: 0.1.0
        version: 0.1.0

snapshots:

  '@smush/runtime@0.1.0':
    resolution: {integrity: sha512-fakefakefakefakefakefakefakefakefakefakefakefakefakefakefakefakefakefakefakefake==}
`)
	writeFile(t, dir, "src/main.ts", source)
	writeFile(t, dir, "node_modules/@smush/runtime/package.json",
		`{"name":"@smush/runtime","version":"0.1.0","main":"index.js","module":"index.js","exports":{".":"./index.js"}}`)
	writeFile(t, dir, "node_modules/@smush/runtime/index.js", `export function installGuest() {
  const receiveMessage = function receiveMessage(message) { return message; };
  const startApp = function startApp() { return undefined; };
  globalThis.__smushGuest = { receive: receiveMessage, start: startApp };
}
`)
	return dir
}

func runCLI(t *testing.T, args ...string) (string, string, error) {
	t.Helper()
	var out, errOut bytes.Buffer
	app := &App{Out: &out, Err: &errOut, input: strings.NewReader("")}
	root := newRoot(app)
	root.SetArgs(args)
	err := root.Execute()
	return out.String(), errOut.String(), err
}

func mustRunCLI(t *testing.T, args ...string) (string, string) {
	t.Helper()
	out, errOut, err := runCLI(t, args...)
	if err != nil {
		t.Fatalf("smush %s: %v\n%s", strings.Join(args, " "), err, errOut)
	}
	return out, errOut
}

// deployedBundle runs `smush deploy` against a stub server and returns the
// bundle the release path uploaded, the command's JSON output and its stderr.
func deployedBundle(t *testing.T, project string) ([]byte, string, string) {
	t.Helper()
	var uploaded []byte
	var parts []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mr := multipart.NewReader(r.Body, params["boundary"])
		for {
			part, err := mr.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			data, err := io.ReadAll(part)
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			parts = append(parts, part.FormName())
			if part.FormName() == "bundle" {
				uploaded = data
			}
		}
		fmt.Fprint(w, `{"generation":7}`)
	}))
	defer srv.Close()
	t.Setenv("SMUSH_SERVER", srv.URL)
	t.Setenv("SMUSH_TOKEN", "fake-token")
	out, errOut := mustRunCLI(t, "deploy", project, "--json")
	if len(uploaded) == 0 {
		t.Fatalf("no bundle uploaded; parts=%v out=%s", parts, out)
	}
	return uploaded, out, errOut
}

// TestDeployBuildMinifies is the release path: what deploy uploads is minified,
// smaller than the plain build, and still carries the host boundary.
func TestDeployBuildMinifies(t *testing.T) {
	dir := guestProject(t, fillerSource(400))
	uploaded, out, _ := deployedBundle(t, dir)

	plain, _ := mustRunCLI(t, "build", "--project", dir, "--json")
	local, err := os.ReadFile(filepath.Join(dir, ".smush", "build", "bundle.js"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(local), "// src/main.ts") || !strings.Contains(string(local), "step000") {
		t.Fatalf("default build output is not the readable unminified bundle:\n%.400s", local)
	}
	if !strings.Contains(plain, `"minified":false`) {
		t.Fatalf("default build must stay unminified: %s", plain)
	}
	if len(uploaded) >= len(local) {
		t.Fatalf("deploy bundle %d bytes is not smaller than the unminified build %d bytes", len(uploaded), len(local))
	}
	text := string(uploaded)
	for _, want := range []string{"globalThis.__smushApp", "__smushGuest", "receive", "start"} {
		if !strings.Contains(text, want) {
			t.Fatalf("minified release bundle lost %q:\n%.600s", want, text)
		}
	}
	// The size report rides along with the deploy result and says "minified",
	// measured against the tightest declared target (watchos).
	if !strings.Contains(out, `"minified":true`) || !strings.Contains(out, `"target":"watchos"`) {
		t.Fatalf("deploy JSON lacks the minified watchos size report: %s", out)
	}
	if strings.Contains(out, `"minified":false`) {
		t.Fatalf("deploy JSON reports an unminified build: %s", out)
	}
}

// TestDeployWarnsAtHalfTheLimit checks the §5.2 warning reaches the operator on
// the release path too: warnings go to stderr so --json stdout stays parseable.
func TestDeployWarnsAtHalfTheLimit(t *testing.T) {
	var sb strings.Builder
	sb.WriteString("const parts: string[] = [];\n")
	for i := 0; i < 20000; i++ {
		sb.WriteString("parts.push(\"chunk-")
		sb.WriteString(strings.Repeat("x", 40))
		sb.WriteString(strings.Repeat("y", 8))
		sb.WriteString("-")
		sb.WriteByte(byte('a' + i%26))
		sb.WriteString(fmt.Sprintf("%d", i))
		sb.WriteString("\");\n")
	}
	sb.WriteString("export default parts.join(\"\");\n")

	dir := guestProject(t, sb.String())
	_, out, errOut := deployedBundle(t, dir)
	if !strings.Contains(errOut, "bundle is ") || !strings.Contains(errOut, "% of the watchos limit") {
		t.Fatalf("stderr lacks the size warning:\n%s", errOut)
	}
	if !strings.Contains(out, `"generation":7`) {
		t.Fatalf("deploy should still have uploaded: %s", out)
	}
}

// TestBuildCommandMinifyAndTargetFlags covers the new `smush build` flags: the
// defaults are unchanged, --minify/--target are honoured, and --help says so.
func TestBuildCommandMinifyAndTargetFlags(t *testing.T) {
	dir := guestProject(t, fillerSource(400))

	plain, _ := mustRunCLI(t, "build", "--project", dir, "--json")
	if !strings.Contains(plain, `"minified":false`) {
		t.Fatalf("default build must stay unminified: %s", plain)
	}
	if !strings.Contains(plain, `"target":"preview"`) || !strings.Contains(plain, `"limitBytes":10485760`) {
		t.Fatalf("default build must stay on the preview budget: %s", plain)
	}
	defaultBytes, err := os.ReadFile(filepath.Join(dir, ".smush", "build", "bundle.js"))
	if err != nil {
		t.Fatal(err)
	}

	minified, _ := mustRunCLI(t, "build", "--project", dir, "--minify", "--target", "watchos", "--json")
	if !strings.Contains(minified, `"minified":true`) || !strings.Contains(minified, `"target":"watchos"`) {
		t.Fatalf("--minify/--target not honoured: %s", minified)
	}
	if !strings.Contains(minified, `"limitBytes":2097152`) {
		t.Fatalf("watchos 2 MiB limit not reported: %s", minified)
	}
	got, err := os.ReadFile(filepath.Join(dir, ".smush", "build", "bundle.js"))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) >= len(defaultBytes) {
		t.Fatalf("--minify did not shrink the output: %d -> %d", len(defaultBytes), len(got))
	}

	// An unknown target is rejected by the build, not silently previewed.
	_, _, err = runCLI(t, "build", "--project", dir, "--target", "visionos", "--json")
	if err == nil {
		t.Fatal("expected an unknown target to fail")
	}
	if problem := problemFrom(err); problem == nil || !strings.Contains(problem.Message, "unknown build target") {
		t.Fatalf("error: %v", err)
	}

	// Help text documents the new flags (§5.1).
	root := newRoot(&App{Out: &bytes.Buffer{}, Err: &bytes.Buffer{}, input: strings.NewReader("")})
	cmd, _, err := root.Find([]string{"build"})
	if err != nil {
		t.Fatal(err)
	}
	usage := cmd.UsageString()
	for _, want := range []string{"--minify", "--target", "watchos"} {
		if !strings.Contains(usage, want) {
			t.Fatalf("build --help does not mention %q:\n%s", want, usage)
		}
	}
	if !strings.Contains(cmd.Long, "smush deploy") || !strings.Contains(cmd.Long, "unminified") {
		t.Fatalf("build long help must state the minify default:\n%s", cmd.Long)
	}
}
