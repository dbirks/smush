package cli

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/dbirks/smush/internal/config"
	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/scaffold"
)

// --------------------------------------------------------------------------- asExit

// TestAsExitClassifiesExitErrors pins the seam Execute uses to tell a classified usage failure
// (exit 2, M1-R-012) apart from an ordinary error, including when the ExitError is wrapped.
func TestAsExitClassifiesExitErrors(t *testing.T) {
	usage := &ExitError{Problem: httpx.Errorf(httpx.CodeInvalidArgument, "bad flag"), Usage: true}
	fail := &ExitError{Problem: httpx.Errorf(httpx.CodeNotFound, "missing app")}

	var target *ExitError
	if !asExit(usage, &target) || target != usage {
		t.Fatalf("direct ExitError: ok=%v target=%v", asExit(usage, &target), target)
	}
	if !target.Usage {
		t.Error("Usage flag lost")
	}

	target = nil
	wrapped := fmt.Errorf("deploy: %w", fail)
	if !asExit(wrapped, &target) || target != fail {
		t.Fatalf("wrapped ExitError: %v", target)
	}
	if target.Usage {
		t.Error("plain failure must not be flagged as usage")
	}

	target = nil
	if asExit(errors.New("boom"), &target) {
		t.Fatal("plain error must not match")
	}

	// A Problem that is not an ExitError is a command failure, not a usage error.
	target = nil
	if asExit(httpx.Errorf(httpx.CodeConflict, "locked"), &target) {
		t.Fatal("bare Problem must not match ExitError")
	}

	if asExit(nil, &target) {
		t.Fatal("nil error must not match")
	}
}

// --------------------------------------------------------------------------- Stream

func TestAppStreamEmitsOneJSONDocumentPerCall(t *testing.T) {
	var out bytes.Buffer
	app := &App{Out: &out, Err: io.Discard, input: strings.NewReader("")}
	app.Stream(map[string]any{"seq": 1, "msg": "hello"})
	app.Stream(map[string]any{"seq": 2, "msg": "bye"})

	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	if len(lines) != 2 {
		t.Fatalf("want 2 newline-delimited documents, got %d: %q", len(lines), out.String())
	}
	for i, line := range lines {
		if !json.Valid([]byte(line)) {
			t.Fatalf("line %d is not JSON: %q", i, line)
		}
	}
	var first map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &first); err != nil {
		t.Fatal(err)
	}
	if first["msg"] != "hello" || fmt.Sprint(first["seq"]) != "1" {
		t.Fatalf("payload lost: %q", lines[0])
	}
	if !strings.HasSuffix(out.String(), "\n") {
		t.Error("each Stream record must be newline terminated")
	}

	// Stream is for streaming logs: it stays JSON even when the command is not in --json mode,
	// and it never writes to the error stream.
	out.Reset()
	var errBuf bytes.Buffer
	app.Err = &errBuf
	app.Stream(map[string]any{"seq": 3})
	if !json.Valid(out.Bytes()) || errBuf.Len() != 0 {
		t.Fatalf("stream must bypass human mode: out=%q err=%q", out.String(), errBuf.String())
	}
}

// --------------------------------------------------------------------------- Confirm

func TestConfirmScriptedAnswers(t *testing.T) {
	cases := []struct {
		name  string
		input string
		want  string // "" == approve, "declined" == DENIED problem
	}{
		{"yes-abbrev", "y\n", ""},
		{"yes-uppercase", "Y\n", ""},
		{"yes-word", "yes\n", ""},
		{"yes-mixed-case-padded", "  YeS  \n", ""},
		{"no", "n\n", "declined"},
		{"no-empty-line", "\n", "declined"},
		{"no-garbage", "maybe\n", "declined"},
		{"default-on-eof", "y", ""}, // bare "y" without newline: EOF still answers yes
		{"declined-on-bare-eof", "", "declined"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out, errBuf bytes.Buffer
			app := &App{Out: &out, Err: &errBuf, input: strings.NewReader(tc.input)}
			err := app.Confirm(false, "drop the release")
			if tc.want == "" {
				if err != nil {
					t.Fatalf("approve %q: %v", tc.input, err)
				}
				return
			}
			p := problemFrom(err)
			if p == nil || p.Code != httpx.CodeDenied {
				t.Fatalf("decline %q: want DENIED, got %v", tc.input, err)
			}
			if exitCode(err) != 4 {
				t.Errorf("declined confirmation must exit 4, got %d", exitCode(err))
			}
		})
	}
}

func TestConfirmPromptAndShortCircuits(t *testing.T) {
	var out, errBuf bytes.Buffer
	app := &App{Out: &out, Err: &errBuf, input: strings.NewReader("")}
	if err := app.Confirm(true, "drop the release"); err != nil {
		t.Fatalf("--confirm must approve without prompting: %v", err)
	}
	if errBuf.Len() != 0 {
		t.Fatalf("--confirm wrote a prompt: %q", errBuf.String())
	}

	errBuf.Reset()
	app.NonInteractive = true
	err := app.Confirm(false, "drop the release")
	var ee *ExitError
	if !asExit(err, &ee) || !ee.Usage {
		t.Fatalf("non-interactive decline must be a usage error, got %v", err)
	}
	if p := ee.Problem; p == nil || p.Code != httpx.CodeInvalidArgument || !strings.Contains(p.Message, "--confirm") {
		t.Fatalf("non-interactive answer must name the remedy: %+v", p)
	}
	if exitCode(err) != 2 {
		t.Fatalf("exit code: %d", exitCode(err))
	}
	if errBuf.Len() != 0 {
		t.Fatalf("--non-interactive must not prompt: %q", errBuf.String())
	}

	errBuf.Reset()
	app.NonInteractive = false
	if err := app.Confirm(false, "restart"); err == nil {
		t.Fatal("EOF must decline")
	}
	if got := errBuf.String(); got != "restart? [y/N] " {
		t.Fatalf("prompt text: %q", got)
	}
}

// errReader fails on the first Read so the prompt's I/O error path (not EOF) is reachable.
type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("stdin is broken pipe") }

func TestConfirmPropagatesReadError(t *testing.T) {
	app := &App{Out: io.Discard, Err: io.Discard, input: errReader{}}
	err := app.Confirm(false, "drop it")
	if err == nil {
		t.Fatal("want read error")
	}
	if p := problemFrom(err); p != nil {
		t.Fatalf("raw I/O failure must not be reclassified as a Problem: %+v", p)
	}
	if !strings.Contains(err.Error(), "broken pipe") {
		t.Fatalf("error must be the reader's: %v", err)
	}
}

// --------------------------------------------------------------------------- printTemplates

func TestPrintTemplatesHumanAndJSON(t *testing.T) {
	tmpls, err := scaffold.List()
	if err != nil || len(tmpls) == 0 {
		t.Skipf("no embedded templates to assert against: %v", err)
	}
	var counter *scaffold.Template
	for i := range tmpls {
		if tmpls[i].Name == "counter" {
			counter = &tmpls[i]
		}
	}
	if counter == nil {
		t.Skip("counter template not embedded")
	}

	var out bytes.Buffer
	app := &App{Out: &out, Err: io.Discard, input: strings.NewReader("")}
	if err := printTemplates(app); err != nil {
		t.Fatal(err)
	}
	// Column layout: name padded to 16, right-aligned file count, then the description.
	row := regexp.MustCompile(`(?m)^counter {2,}\d+ files  \S`)
	if loc := row.FindStringIndex(out.String()); loc == nil {
		t.Fatalf("counter row missing from:\n%s", out.String())
	}
	if !strings.Contains(out.String(), strconv.Itoa(counter.Files)+" files") {
		t.Errorf("file count for counter (%d) missing:\n%s", counter.Files, out.String())
	}
	rowStart := regexp.MustCompile(`(?m)^\S+ {2,}\d+ files  `)
	if got := len(rowStart.FindAllString(out.String(), -1)); got != len(tmpls) {
		t.Errorf("want one table row per template (%d), got %d:\n%s", len(tmpls), got, out.String())
	}

	out.Reset()
	app.JSON = true
	if err := printTemplates(app); err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Schema string `json:"schema"`
		OK     bool   `json:"ok"`
		Data   struct {
			Templates []scaffold.Template `json:"templates"`
		} `json:"data"`
	}
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatalf("not one JSON document %q: %v", out.String(), err)
	}
	if doc.Schema != "smush.cli/v1" || !doc.OK || len(doc.Data.Templates) != len(tmpls) {
		t.Fatalf("bad JSON envelope: %s", out.String())
	}
	if doc.Data.Templates[0].Name == "" || doc.Data.Templates[0].Files == 0 {
		t.Fatalf("template records incomplete: %+v", doc.Data.Templates[0])
	}

	// `smush init --list` is the only caller; prove the flag wires to printTemplates.
	out.Reset()
	app = &App{Out: &out, Err: io.Discard, input: strings.NewReader("")}
	root := newRoot(app)
	root.SetArgs([]string{"init", "--list"})
	if err := root.Execute(); err != nil {
		t.Fatalf("init --list: %v", err)
	}
	if !row.MatchString(out.String()) {
		t.Fatalf("init --list did not print the template table:\n%s", out.String())
	}
}

func TestPrintTemplatesEmptyAndError(t *testing.T) {
	old := scaffold.Templates
	defer func() { scaffold.Templates = old }()

	var out bytes.Buffer
	app := &App{Out: &out, Err: io.Discard, input: strings.NewReader("")}

	scaffold.Templates = fstest.MapFS{}
	if err := printTemplates(app); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "no templates are embedded") || !strings.Contains(out.String(), "sync-templates.sh") {
		t.Fatalf("empty tree must tell the operator how to fix it: %q", out.String())
	}

	out.Reset()
	app.JSON = true
	if err := printTemplates(app); err != nil {
		t.Fatal(err)
	}
	var empty struct {
		OK   bool `json:"ok"`
		Data struct {
			Templates []scaffold.Template `json:"templates"`
		} `json:"data"`
	}
	if err := json.Unmarshal(out.Bytes(), &empty); err != nil || !empty.OK || len(empty.Data.Templates) != 0 {
		t.Fatalf("empty tree must be a successful empty list: %q (%v)", out.String(), err)
	}

	// A broken template source is an error, not an empty table.
	out.Reset()
	app.JSON = false
	scaffold.Templates = nil
	err := printTemplates(app)
	if p := problemFrom(err); p == nil {
		t.Fatalf("want Problem from a missing template source, got %v", err)
	} else if p.Code != httpx.CodeInternal {
		t.Fatalf("template source failure must be INTERNAL, got %s", p.Code)
	}
	if out.Len() != 0 {
		t.Fatalf("nothing may be printed before the error: %q", out.String())
	}
}

// --------------------------------------------------------------------------- readLineNoEcho

// readLineNoEcho only turns echo off when stdin really is a terminal; every other input falls
// back to a plain line read with CRLF stripped. These cases exercise that fallback (a TTY branch
// needs a pty and is covered by the e2e scripts instead).
func TestReadLineNoEchoNonTerminalFallback(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"newline", "hunter2\n", "hunter2"},
		{"crlf", "hunter2\r\n", "hunter2"},
		{"no-trailing-newline-eof", "hunter2", "hunter2"},
		{"empty-line", "\n", ""},
		{"keeps-inner-cr", "a\rb\n", "a\rb"},
		{"trailing-cr-only", "abc\r", "abc"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := writeTempFile(t, tc.in)
			got, err := readLineNoEcho(f, bufio.NewReader(f))
			if err != nil {
				t.Fatalf("%q: %v", tc.in, err)
			}
			if got != tc.want {
				t.Fatalf("%q -> %q, want %q", tc.in, got, tc.want)
			}
		})
	}

	t.Run("second line uses the same reader", func(t *testing.T) {
		f := writeTempFile(t, "first\nsecond\n")
		r := bufio.NewReader(f)
		for _, want := range []string{"first", "second"} {
			got, err := readLineNoEcho(f, r)
			if err != nil || got != want {
				t.Fatalf("got %q, %v; want %q", got, err, want)
			}
		}
		if _, err := readLineNoEcho(f, r); err != nil {
			t.Fatalf("exhausted reader must return an empty line, not %v", err)
		}
	})

	t.Run("read error propagates", func(t *testing.T) {
		f := writeTempFile(t, "")
		_, err := readLineNoEcho(f, bufio.NewReader(errReader{}))
		if err == nil || !strings.Contains(err.Error(), "broken pipe") {
			t.Fatalf("want the reader's error, got %v", err)
		}
	})
}

func writeTempFile(t *testing.T, content string) *os.File {
	t.Helper()
	path := filepath.Join(t.TempDir(), "input")
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return f
}

// TestReadAdminPasswordOffline covers readLineNoEcho's call site when the input is not a terminal:
// the password is taken verbatim from stdin and validated, with no prompt on the output stream.
func TestReadAdminPasswordOffline(t *testing.T) {
	var prompt bytes.Buffer
	got, err := readAdminPassword(strings.NewReader("hunter2\r\n"), &prompt, true)
	if err != nil || got != "hunter2" {
		t.Fatalf("got %q, %v", got, err)
	}
	if prompt.Len() != 0 {
		t.Errorf("non-interactive read must not prompt: %q", prompt.String())
	}
	if _, err := readAdminPassword(strings.NewReader("\n"), io.Discard, true); problemFrom(err) == nil {
		t.Fatal("empty password must be rejected")
	}
	if _, err := readAdminPassword(strings.NewReader(""), io.Discard, true); problemFrom(err) == nil {
		t.Fatal("EOF with no password must be rejected")
	}
	if _, err := readAdminPassword(errReader{}, io.Discard, true); err == nil || problemFrom(err) != nil {
		t.Fatalf("read failure must propagate raw, got %v", err)
	}
}

// --------------------------------------------------------------------------- detach + tty helpers

// TestDetachProcessMarksNewSession checks only the pure decision: which spawn attributes the
// helper sets. It never starts a process.
func TestDetachProcessMarksNewSession(t *testing.T) {
	cmd := &exec.Cmd{Path: "/bin/does-not-exist"}
	detachProcess(cmd)
	if cmd.SysProcAttr == nil {
		t.Fatal("detachProcess must set SysProcAttr")
	}
	field := "Setsid"
	if runtime.GOOS == "windows" {
		field = "CreationFlags"
	}
	v := reflect.ValueOf(cmd.SysProcAttr).Elem().FieldByName(field)
	if runtime.GOOS == "windows" {
		const createNewProcessGroup = 0x0000_0200
		if !v.IsValid() || v.Uint() != createNewProcessGroup {
			t.Fatalf("CreationFlags must be CREATE_NEW_PROCESS_GROUP: %+v", cmd.SysProcAttr)
		}
		return
	}
	if !v.IsValid() || !v.Bool() {
		t.Fatalf("unix children must get their own session: %+v", cmd.SysProcAttr)
	}
	if cmd.Process != nil {
		t.Fatal("detachProcess must not start the child")
	}
}

func TestIsOutTTYRejectsEveryNonTerminalWriter(t *testing.T) {
	if isOutTTY(io.Discard) {
		t.Error("io.Discard is not a terminal")
	}
	if isOutTTY(&bytes.Buffer{}) {
		t.Error("a buffer is not a terminal")
	}
	// The negative result must come from the tty check, not from the type assertion: an *os.File
	// that is not a terminal still has to report false. This is what keeps the bootstrap token off
	// a redirected stdout (`smush serve > log`).
	check := func(name string, f *os.File) {
		if isOutTTY(f) {
			t.Errorf("%s is not a terminal", name)
		}
	}
	f := writeTempFile(t, "x")
	check("regular file, read mode", f)
	w, err := os.Create(filepath.Join(t.TempDir(), "redirected"))
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	check("regular file, write mode", w)
	if runtime.GOOS != "windows" {
		if dev, err := os.Open(os.DevNull); err == nil {
			defer dev.Close()
			check("character device "+os.DevNull, dev)
		}
	}
}

func TestIsLoopbackListen(t *testing.T) {
	cases := map[string]bool{
		"127.0.0.1:8080":      true,
		"127.0.0.53:1":        true,
		"localhost:8080":      true,
		"LOCALHOST:8080":      false, // net.ParseIP is case-sensitive; only the literal is trusted
		"[::1]:8443":          true,
		"0.0.0.0:8080":        false,
		"[::]:8080":           false,
		":8080":               false,
		"10.0.0.5:8080":       false,
		"192.168.1.10:1":      false,
		"no-port":             false,
		"":                    false,
		"too:many:colons":     false,
		"app.example.com:443": false,
	}
	for addr, want := range cases {
		if got := isLoopbackListen(addr); got != want {
			t.Errorf("isLoopbackListen(%q) = %v, want %v", addr, got, want)
		}
	}
}

func TestCanOpenBrowserDecision(t *testing.T) {
	switch runtime.GOOS {
	case "darwin", "windows":
		t.Setenv("DISPLAY", "")
		t.Setenv("WAYLAND_DISPLAY", "")
		if !canOpenBrowser() {
			t.Error("desktop platforms always have an opener")
		}
	default:
		t.Setenv("DISPLAY", "")
		t.Setenv("WAYLAND_DISPLAY", "")
		if canOpenBrowser() {
			t.Error("headless unix box has no browser")
		}
		t.Setenv("DISPLAY", ":0")
		if !canOpenBrowser() {
			t.Error("DISPLAY means an X session")
		}
		t.Setenv("DISPLAY", "")
		t.Setenv("WAYLAND_DISPLAY", "wayland-0")
		if !canOpenBrowser() {
			t.Error("WAYLAND_DISPLAY means a compositor")
		}
	}
}

// TestDashboardURLForServerUnparsableListen covers the last branch of the pure URL decision: a
// listen address that is not host:port is echoed back rather than dropped.
func TestDashboardURLForServerUnparsableListen(t *testing.T) {
	got := dashboardURLForServer(config.Server{Listen: "unixsocketpath"})
	if got != "http://unixsocketpath" {
		t.Fatalf("got %q", got)
	}
	got = dashboardURLForServer(config.Server{Listen: "unixsocketpath", TLSCert: "/tmp/x.pem"})
	if got != "https://unixsocketpath" {
		t.Fatalf("TLS scheme: %q", got)
	}
}

// --------------------------------------------------------------------------- preview driver helpers

func TestPreviewPIDFileUnderCacheDir(t *testing.T) {
	home := t.TempDir()
	got, err := previewPIDFile(home, "01ARZ3NDEKTSV4RRFFQ69G5FAV")
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(filepath.Clean(home), "cache", "preview", "01ARZ3NDEKTSV4RRFFQ69G5FAV.pid")
	if got != want {
		t.Fatalf("pid file path:\n got %s\nwant %s", got, want)
	}
	if filepath.Dir(filepath.Dir(got)) != filepath.Join(filepath.Clean(home), "cache") {
		t.Error("pid files must live under the cache directory")
	}

	t.Setenv("HOME", "")
	if _, err := previewPIDFile("~", "sess"); err == nil {
		t.Fatal("an unresolvable home must be an error, not a path under \"\"")
	}
}

// TestStopPreviewDriverNeverSignalsAnArbitraryProcess covers the pid-file reader's decisions: a
// missing file, an unreadable pid and a pid that cannot exist must all leave no signal behind, and
// the pid file must be consumed either way.
func TestStopPreviewDriverConsumesPidFile(t *testing.T) {
	home := t.TempDir()
	pidFile := mustPreviewPIDFile(t, home, "missing")
	stopPreviewDriver(home, "missing") // no file at all: nothing to do, must not panic or create one
	if _, err := os.Stat(pidFile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stop must not invent a pid file: %v", err)
	}

	for _, tc := range []struct {
		name string
		pid  string
	}{
		{"not-a-number", "not-a-pid"},
		{"negative", "-7"},
		{"zero", "0"},
		{"one", "1"},         // init: never signal
		{"huge", deadPID(t)}, // beyond pid_max: no such process
		{"empty", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			id := "sess-" + strings.ReplaceAll(tc.name, "-", "")
			file := mustPreviewPIDFile(t, home, id)
			if err := os.WriteFile(file, []byte(tc.pid+"  \n"), 0600); err != nil {
				t.Fatal(err)
			}
			stopPreviewDriver(home, id)
			if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("pid file for %q must be removed after stop, stat: %v", tc.pid, err)
			}
		})
	}

	// An unresolvable home directory is swallowed: stop is best effort and runs after a successful
	// server-side close.
	t.Setenv("HOME", "")
	stopPreviewDriver("~", "any")
}

func mustPreviewPIDFile(t *testing.T, home, id string) string {
	t.Helper()
	p, err := previewPIDFile(home, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
		t.Fatal(err)
	}
	return p
}

// deadPID returns a pid that cannot exist on this machine, so the signal path can be exercised
// without any chance of touching a real process.
func deadPID(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "linux" {
		if data, err := os.ReadFile("/proc/sys/kernel/pid_max"); err == nil {
			if max, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil && max > 0 && max < math.MaxInt32 {
				return strconv.Itoa(max + 1)
			}
		}
	}
	return strconv.Itoa(math.MaxInt32)
}

// TestLaunchPreviewDriverFailsBeforeSpawning covers everything up to the fork: the pid file lives
// under the cache tree and a home directory that cannot hold it is an error before any child is
// started (the child itself needs node + Playwright and is covered by the e2e driver test).
func TestLaunchPreviewDriverFailsBeforeSpawning(t *testing.T) {
	dir := t.TempDir()
	fileAsHome := filepath.Join(dir, "not-a-directory")
	if err := os.WriteFile(fileAsHome, []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	// The node path is deliberately unresolvable: if the pid-dir guard were skipped the child would
	// fail at start instead, which is what this assertion distinguishes.
	err := launchPreviewDriver(fileAsHome, "smush-test-node-missing", dir, "http://127.0.0.1:9999", "sess-1", "fake-token")
	if err == nil {
		t.Fatal("a home that is a regular file cannot hold a pid file")
	}
	if !strings.Contains(err.Error(), "not a directory") {
		t.Fatalf("want the pid-dir failure, got %v", err)
	}
	if strings.Contains(err.Error(), "preview driver") {
		t.Fatalf("must fail before touching the child: %v", err)
	}
	if problemFrom(err) != nil {
		t.Errorf("filesystem failure is not a classified problem: %+v", problemFrom(err))
	}
}

func TestPreviewDriverCommandShape(t *testing.T) {
	cmd, closeStdin, err := previewDriverCommand(
		"/usr/bin/node", "/repo/smush", "http://127.0.0.1:9401", "sess-9", "/home/u/.smush/cache/preview/sess-9.pid", "tkn-abc")
	if err != nil {
		t.Fatal(err)
	}
	defer closeStdin()

	if cmd.Path != "/usr/bin/node" {
		t.Errorf("Path = %s", cmd.Path)
	}
	wantArgs := []string{
		"/usr/bin/node",
		filepath.Join("/repo/smush", "scripts", "preview-driver.mjs"),
		"http://127.0.0.1:9401",
		"sess-9",
		"/home/u/.smush/cache/preview/sess-9.pid",
	}
	if strings.Join(cmd.Args, "\x00") != strings.Join(wantArgs, "\x00") {
		t.Fatalf("args = %#v", cmd.Args)
	}
	if cmd.Dir != "/repo/smush" {
		t.Errorf("Dir = %s", cmd.Dir)
	}
	for _, a := range cmd.Args {
		if strings.Contains(a, "tkn-abc") {
			t.Errorf("one-time token must never be an argument (M8-002): %s", a)
		}
	}
	if cmd.Stdin == nil {
		t.Fatal("token must reach the driver over stdin")
	}
	buf := make([]byte, 64)
	n, err := cmd.Stdin.Read(buf)
	if err != nil && err != io.EOF {
		t.Fatal(err)
	}
	if string(buf[:n]) != "tkn-abc\n" {
		t.Fatalf("stdin carried %q", buf[:n])
	}
}
