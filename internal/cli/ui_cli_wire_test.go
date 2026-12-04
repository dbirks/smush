package cli

// AC-17 end-to-end wire test: `smush ui` against a live preview session, closing
// the gap .work-status-audit-b/audit.md records ("no automated test drives
// `smush ui …` end to end"). It starts the wired server, deploys the canonical
// counter release from protocol/fixtures/bundles/counter, opens a preview
// session, attaches a preview-page stand-in and drives the real CLI command tree
// for `ui snapshot`, `ui tap`, `ui logs` and `ui screenshot`.
//
// The count values are not scripted: the stand-in fetches the bundle the session
// serves, runs exactly those bytes in QuickJS (internal/backend/wasm's engine)
// and renders snapshots from the `ui.commit` messages the guest itself posted, so
// the tap moves the counter through the guest's own `ui.event` handler. Screenshot
// needs a browser, so the driver's documented failure is asserted instead: no
// PNG, no pixel claim.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/api"
	"github.com/dbirks/smush/internal/backend/wasm"
	"github.com/dbirks/smush/internal/config"
	"github.com/dbirks/smush/internal/httpx"
	"github.com/fastschema/qjs"
)

const (
	uiWireAppKey = "dev.smush.demo.counter"
	uiWireMarker = "raw-counter-1"
)

func TestUICLIDrivesLivePreviewSession(t *testing.T) {
	ctx := context.Background()
	origin, bootToken := uiWireServer(t, ctx)
	home := t.TempDir()
	// SMUSH_TOKEN stays empty, so the CLI has to read the file `login` wrote.
	t.Setenv("SMUSH_HOME", home)
	t.Setenv("SMUSH_SERVER", origin)
	t.Setenv("SMUSH_TOKEN", "")

	// First run (CLI-01 / S-03): `smush login --bootstrap` redeems the one-time
	// token over the loopback API, so from here on everything is CLI-driven.
	uiWireMust(t, bootToken+"\n", "login", "--bootstrap", "--label", "ui-wire-test", "--json")
	token := uiWireToken(t, home)

	// Catalogue entry, then the canonical counter release from protocol/fixtures.
	uiWireMust(t, "", "apps", "create", uiWireAppKey, "Counter", "--json")
	fixture, err := os.ReadFile(filepath.Join("..", "..", "protocol", "fixtures", "bundles", "counter", "bundle.js"))
	if err != nil || !bytes.Contains(fixture, []byte(uiWireMarker)) {
		t.Fatalf("canonical counter fixture: %v", err)
	}
	uiWireUpload(t, origin, token, fixture)

	// `--headless=false` creates the session and skips the Node/Playwright driver.
	started := uiWireMust(t, "", "preview", "start", uiWireAppKey,
		"--profile", "watch", "--headless=false", "--json")
	sessionID := uiWireString(t, started, "id")
	consoleURL := uiWireString(t, started, "consoleUrl")
	if !strings.HasPrefix(consoleURL, origin+"/#/preview/"+sessionID) {
		t.Fatalf("consoleUrl = %q, want the admin origin %q plus the session path", consoleURL, origin)
	}

	page := uiWireAttachPage(t, ctx, origin, token, sessionID, string(fixture))
	defer page.shutdown()

	// --- ui snapshot: the deployed guest really renders count 0 -----------------
	first := uiWireMust(t, "", "ui", "snapshot", "--session", sessionID, "--json")
	if got := uiWireString(t, first, "instanceId"); got != uiWireMarker {
		t.Fatalf("snapshot instanceId = %q, want the fixture instance %q", got, uiWireMarker)
	}
	if got, _ := uiWireElement(t, first, "count-value")["label"].(string); got != "0" {
		t.Fatalf("first snapshot count-value = %q, want \"0\"", got)
	}
	human, humanErr, err := uiWireRun("", "ui", "snapshot", "--session", sessionID)
	if err != nil {
		t.Fatalf("human ui snapshot: %v\n%s", err, humanErr)
	}
	if !strings.Contains(human, "text \"0\"") || !strings.Contains(human, "button \"Increment\"") {
		t.Fatalf("human snapshot lost the semantic tree:\n%s", human)
	}

	// Refs belong to the latest snapshot (W-03), so the press target is taken
	// from the snapshot issued just before `ui tap`.
	fresh := uiWireMust(t, "", "ui", "snapshot", "--session", sessionID, "--json")
	incRef := uiWireString(t, uiWireElement(t, fresh, "increment"), "ref")

	// --- ui tap: the press travels back into the guest -------------------------
	tapped := uiWireMust(t, "", "ui", "tap", incRef, "--session", sessionID, "--json")
	if ok, _ := tapped["tapped"].(bool); !ok {
		t.Fatalf("tap result = %v, want tapped:true", tapped)
	}
	if id, _ := tapped["nodeId"].(string); id != "inc-btn" {
		t.Fatalf("tap nodeId = %q, want the fixture button id", id)
	}

	second := uiWireMust(t, "", "ui", "snapshot", "--session", sessionID, "--json")
	if got, _ := uiWireElement(t, second, "count-value")["label"].(string); got != "1" {
		t.Fatalf("snapshot after tap count-value = %q, want \"1\"", got)
	}
	if rev, _ := second["revision"].(float64); rev != 1 {
		t.Fatalf("snapshot after tap revision = %v, want 1", second["revision"])
	}

	// That commit invalidated the outstanding ref: W-03, exit code 6.
	staleOut, staleErr, err := uiWireRun("", "ui", "tap", incRef, "--session", sessionID, "--json")
	p := problemFrom(err)
	if p == nil || p.Code != httpx.CodeStaleRevision {
		t.Fatalf("stale ref: want STALE_REVISION, got %v (%s %s)", err, staleOut, staleErr)
	}
	if !strings.Contains(p.Message, "take a new snapshot") || exitCode(err) != 6 {
		t.Fatalf("stale ref: message %q, exit code %d", p.Message, exitCode(err))
	}

	// --- ui logs: the host log ring round-trips through the relay --------------
	logged := uiWireMust(t, "", "ui", "logs", "--session", sessionID, "--json")
	entries, _ := logged["logs"].([]any)
	if len(entries) == 0 {
		t.Fatalf("ui logs returned no entries: %v", logged)
	}
	flat, _ := json.Marshal(entries)
	if !bytes.Contains(flat, []byte("Guest ready (script)")) {
		t.Fatalf("ui logs lost the guest's ready message: %s", flat)
	}

	// --- ui screenshot: no browser, so the documented UNAVAILABLE skip ---------
	png := filepath.Join(t.TempDir(), "preview.png")
	shotOut, shotErr, err := uiWireRun("", "ui", "screenshot", "--session", sessionID,
		"--output", png, "--timeout-ms", "8000", "--json")
	if p := problemFrom(err); p == nil || p.Code != httpx.CodeUnavailable {
		t.Fatalf("ui screenshot: want UNAVAILABLE, got %v (%s %s)", err, shotOut, shotErr)
	}
	if got := exitCode(err); got != 7 {
		t.Fatalf("ui screenshot exit code = %d, want 7", got)
	}
	if _, statErr := os.Stat(png); !os.IsNotExist(statErr) {
		t.Fatalf("ui screenshot wrote %s without a browser (stat: %v)", png, statErr)
	}

	// --- AC-17 redaction: nothing guest- or agent-facing carries a credential --
	cookie, csrf, driver := page.credentials()
	secrets := map[string]string{"admin origin": origin, "console URL": consoleURL,
		"bootstrap token": bootToken, "admin token": token, "session cookie": cookie,
		"CSRF token": csrf, "driver token": driver}
	published := map[string]string{
		"ui snapshot --json": uiWireJSON(first), "ui snapshot": human,
		"ui snapshot --json (2)": uiWireJSON(second), "ui tap --json": uiWireJSON(tapped),
		"ui logs --json": uiWireJSON(logged), "ui screenshot (failure)": shotErr + shotOut,
	}
	for label, body := range page.payloads() {
		published["preview page "+label] = body
	}
	for name, secret := range secrets {
		if secret == "" {
			t.Fatalf("test setup lost the %s", name)
		}
		for label, body := range published {
			if strings.Contains(body, secret) {
				t.Errorf("%s leaks the %s: %.200s", label, name, body)
			}
		}
	}
}

// uiWireServer starts the wired control plane on a loopback httptest listener.
func uiWireServer(t *testing.T, ctx context.Context) (origin, bootToken string) {
	t.Helper()
	paths, err := config.ResolvePaths(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	srv, err := api.New(ctx, api.Options{Paths: paths, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatalf("api.New: %v", err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	boot, created, err := srv.Bootstrap(ctx)
	if err != nil || !created || boot == "" {
		t.Fatalf("Bootstrap = %q, created %v, err %v", boot, created, err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts.URL, boot
}

// uiWireRun drives the real cobra tree in-process and reports both streams.
func uiWireRun(stdin string, args ...string) (string, string, error) {
	var out, errOut bytes.Buffer
	app := &App{Out: &out, Err: &errOut, input: strings.NewReader(stdin)}
	root := newRoot(app)
	root.SetArgs(args)
	err := root.Execute()
	return out.String(), errOut.String(), err
}

// uiWireMust runs a CLI command and returns the data of its --json envelope.
func uiWireMust(t *testing.T, stdin string, args ...string) map[string]any {
	t.Helper()
	out, errOut, err := uiWireRun(stdin, args...)
	if err != nil {
		t.Fatalf("smush %s: %v\n%s", strings.Join(args, " "), err, errOut)
	}
	var env struct {
		Schema string         `json:"schema"`
		OK     bool           `json:"ok"`
		Data   map[string]any `json:"data"`
		Error  *httpx.Problem `json:"error"`
	}
	if err := json.Unmarshal([]byte(out), &env); err != nil {
		t.Fatalf("smush %s: not JSON: %q (%v)", strings.Join(args, " "), out, err)
	}
	if env.Schema != "smush.cli/v1" || !env.OK || env.Data == nil || env.Error != nil {
		t.Fatalf("smush %s: unexpected envelope %s", strings.Join(args, " "), out)
	}
	return env.Data
}

func uiWireJSON(v map[string]any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// uiWireString reads a required non-empty string field of a JSON object.
func uiWireString(t *testing.T, data map[string]any, key string) string {
	t.Helper()
	s, _ := data[key].(string)
	if s == "" {
		t.Fatalf("field %q missing in %s", key, uiWireJSON(data))
	}
	return s
}

// uiWireElement finds the snapshot element carrying the fixture's testId.
func uiWireElement(t *testing.T, snapshot map[string]any, testID string) map[string]any {
	t.Helper()
	elements, _ := snapshot["elements"].([]any)
	for _, v := range elements {
		if e, _ := v.(map[string]any); e != nil {
			if id, _ := e["testId"].(string); id == testID {
				return e
			}
		}
	}
	t.Fatalf("no element with testId %q in snapshot %s", testID, uiWireJSON(snapshot))
	return nil
}

func uiWireToken(t *testing.T, home string) string {
	t.Helper()
	paths, err := config.ResolvePaths(home)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(paths.AdminTokenFile())
	if err != nil {
		t.Fatalf("admin token after login: %v", err)
	}
	return strings.TrimSpace(string(b))
}

// uiWireUpload posts a generation the way `smush deploy` does: the same
// manifestDraft field and bundle part at POST /api/v1/apps/{id}/generations.
// The fixture is a prebuilt raw §6.1 bundle, so it is uploaded as-is.
func uiWireUpload(t *testing.T, origin, token string, bundle []byte) {
	t.Helper()
	draft, err := json.Marshal(map[string]any{
		"appId": uiWireAppKey, "displayName": "Counter",
		"runtimeRange": ">=1.0.0 <2.0.0", "sdkVersion": "1.0.0",
		"targets":   []string{"watchos", "ios", "android", "preview"},
		"entryKind": "script", "requestedCapabilities": []string{},
		"storageSchemaVersion": 0,
	})
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	check(err)
	body := &bytes.Buffer{}
	mw := multipart.NewWriter(body)
	check(mw.WriteField("manifestDraft", string(draft)))
	part, err := mw.CreateFormFile("bundle", "bundle.js")
	check(err)
	_, err = part.Write(bundle)
	check(err)
	check(mw.Close())
	req, err := http.NewRequest(http.MethodPost, origin+"/api/v1/apps/"+uiWireAppKey+"/generations", body)
	check(err)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	check(err)
	defer resp.Body.Close()
	got, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("generation upload: %d: %s", resp.StatusCode, got)
	}
}

// uiWirePage stands in for the console preview page and its Playwright driver.
// It mirrors the documented debug contract (packages/preview/src/debug.ts,
// host.ts): semantic roles and labels come from the tree the guest committed,
// while bounds stay zero because this host has no layout engine.
type uiWirePage struct {
	t       *testing.T
	base    string
	session string
	client  *http.Client

	mu       sync.Mutex
	cookie   string
	csrf     string
	driver   string
	raw      map[string]string
	rt       *qjs.Runtime
	qctx     *qjs.Context
	posts    []string
	consumed int
	commit   *uiWireTree
	refs     map[string]*uiWireNode
	refSeq   int
	logs     []map[string]any
	logSeq   int
	stop     chan struct{}
	done     chan struct{}
}

// uiWireNode, uiWireTree and uiWireCommand are the §6.1 UI tree and the relay
// command envelope as the preview page sees them.
type uiWireNode struct {
	ID       string         `json:"id"`
	Type     string         `json:"type"`
	Props    map[string]any `json:"props"`
	Children []uiWireNode   `json:"children"`
}
type uiWireTree struct {
	Type       string      `json:"type"`
	InstanceID string      `json:"instanceId"`
	Revision   float64     `json:"revision"`
	Root       *uiWireNode `json:"root"`
	Tree       *uiWireTree `json:"tree"`
	EntryKind  string      `json:"entryKind"`
	Level      string      `json:"level"`
	Message    string      `json:"message"`
}
type uiWireCommand struct {
	ID      string         `json:"id"`
	Command string         `json:"command"`
	Args    map[string]any `json:"args"`
}

// uiWireAttachPage redeems a one-time driver token for the preview session (the
// loopback-only path the shipped driver uses), checks the session really serves
// the deployed bundle, boots it in QuickJS and starts serving commands.
func uiWireAttachPage(t *testing.T, ctx context.Context, origin, token, session, expectBundle string) *uiWirePage {
	t.Helper()
	p := &uiWirePage{t: t, base: origin, session: session,
		client: &http.Client{Timeout: 20 * time.Second}, raw: map[string]string{},
		stop: make(chan struct{}), done: make(chan struct{})}

	var issued struct {
		Token string `json:"token"`
	}
	// M8-002: the driver token travels in a POST body, never an argument or URL.
	p.request(ctx, http.MethodPost, "/preview/sessions/"+session+"/driver-token", token, "", map[string]any{}, &issued, false)
	if issued.Token == "" {
		t.Fatal("driver-token returned no token")
	}

	var redeemed struct {
		CSRFToken  string `json:"csrfToken"`
		ConsoleURL string `json:"consoleUrl"`
	}
	p.request(ctx, http.MethodPost, "/preview/driver/redeem", "", "", map[string]string{"token": issued.Token}, &redeemed, false)
	if redeemed.CSRFToken == "" {
		t.Fatalf("driver redeem returned no CSRF token")
	}
	if !strings.HasPrefix(redeemed.ConsoleURL, origin+"/#/preview/"+session) {
		t.Fatalf("driver redeem consoleUrl = %q", redeemed.ConsoleURL)
	}
	p.mu.Lock()
	p.driver, p.csrf = issued.Token, redeemed.CSRFToken
	p.mu.Unlock()

	// The session must serve the release that was just deployed.
	var served struct {
		Bundle   string          `json:"bundle"`
		Manifest json.RawMessage `json:"manifest"`
	}
	p.request(ctx, http.MethodGet, "/preview/sessions/"+session+"/bundle", "", p.csrfValue(), nil, &served, true)
	if served.Bundle != expectBundle {
		t.Fatalf("the session served a different bundle than the deployed release (%d bytes, want %d)",
			len(served.Bundle), len(expectBundle))
	}
	if !json.Valid(served.Manifest) {
		t.Fatalf("preview bundle endpoint returned an invalid manifest: %s", served.Manifest)
	}

	p.startGuest(ctx, served.Bundle)
	go p.run(ctx)
	deadline := time.Now().Add(30 * time.Second)
	for !p.committed() && time.Now().Before(deadline) {
		select {
		case <-p.stop:
			return p
		case <-time.After(5 * time.Millisecond):
		}
	}
	if !p.committed() {
		t.Fatal("the deployed guest never committed a UI tree")
	}
	return p
}

// startGuest runs the served bundle with the §6.1 host boundary and starts it.
func (p *uiWirePage) startGuest(ctx context.Context, bundle string) {
	p.t.Helper()
	rt, err := qjs.New(qjs.Option{
		Context: ctx, CloseOnContextDone: true,
		QuickJSWasmBytes: wasm.QuickJSWasmBytes(),
		CWD:              filepath.Join(os.TempDir(), "smush-ui-wire-deny-missing"), // absent dir blocks readFile
		MemoryLimit:      16 << 20, MaxStackSize: 4 << 20, Stdout: io.Discard, Stderr: io.Discard,
	})
	if err != nil {
		p.t.Fatalf("quickjs runtime: %v", err)
	}
	p.mu.Lock()
	p.rt, p.qctx = rt, rt.Context()
	p.mu.Unlock()

	c := p.qctx
	c.SetFunc("__uiWirePost", func(this *qjs.This) (*qjs.Value, error) {
		if len(this.Args()) > 0 && this.Args()[0] != nil {
			raw := this.Args()[0].String()
			p.mu.Lock()
			p.posts = append(p.posts, raw)
			p.mu.Unlock()
		}
		return c.NewUndefined(), nil
	})
	host := `globalThis.__smushHost = {
		post: function (raw) { globalThis.__uiWirePost(String(raw)); return true; },
		call: function () { throw new Error("this test page bridges no capabilities"); },
	};`
	for _, step := range []struct{ what, code string }{
		{"host.js", host}, {"bundle.js", bundle}, {"start.js", `globalThis.__smushGuest.start();`},
	} {
		if err := p.eval(step.what, step.code); err != nil {
			p.t.Fatalf("preview guest: %v", err)
		}
	}
	p.drain()
}

// eval runs one top-level script; fastschema/qjs panics when the WASM call
// faults, so the panic is converted to an error (see internal/backend/wasm).
func (p *uiWirePage) eval(what, code string) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("%s: %v", what, r)
		}
	}()
	v, e := p.qctx.Eval(what, qjs.Code(code))
	if e != nil {
		return fmt.Errorf("%s: %w", what, e)
	}
	if v != nil {
		defer func() { _ = recover() }()
		v.Free()
	}
	return nil
}

// drainLocked folds the guest's own messages into the bounded host log ring and
// the current committed tree, following packages/preview/src/host.ts (addLog,
// MAX_LOG_RING and the ui.commit case). Callers hold p.mu.
func (p *uiWirePage) drainLocked() {
	addLog := func(level, message string) {
		p.logSeq++
		p.logs = append(p.logs, map[string]any{"seq": p.logSeq,
			"ts": time.Now().UTC().Format(time.RFC3339Nano), "level": level, "message": message})
		if len(p.logs) > 500 {
			p.logs = p.logs[len(p.logs)-500:]
		}
	}
	for ; p.consumed < len(p.posts); p.consumed++ {
		var msg uiWireTree
		if err := json.Unmarshal([]byte(p.posts[p.consumed]), &msg); err != nil {
			addLog("error", "Invalid guest message: "+err.Error())
			continue
		}
		switch msg.Type {
		case "ready":
			kind := msg.EntryKind
			if kind == "" {
				kind = "script"
			}
			addLog("info", "Guest ready ("+kind+")")
		case "log":
			addLog(msg.Level, msg.Message)
		case "fatal":
			addLog("error", msg.Message)
		}
		if msg.Root != nil || msg.Tree != nil {
			if msg.Root != nil {
				p.commit = &msg
			} else {
				p.commit = msg.Tree
			}
			p.refs = nil // a new commit invalidates the outstanding refs (W-03)
		}
	}
}

func (p *uiWirePage) drain() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.drainLocked()
}

// run serves the page channel (/next) and the driver channel (/driver-next,
// which the relay reserves for screenshot commands).
func (p *uiWirePage) run(ctx context.Context) {
	defer close(p.done)
	defer func() { _ = recover() }()
	defer func() { p.mu.Lock(); rt := p.rt; p.mu.Unlock(); rt.Close() }()
	for {
		select {
		case <-p.stop:
			return
		case <-ctx.Done():
			return
		default:
		}
		var handled bool
		for _, route := range []string{"/next", "/driver-next"} {
			var cmd uiWireCommand
			if len(p.request(ctx, http.MethodGet, "/preview/sessions/"+p.session+route+"?wait=0", "", p.csrfValue(), nil, &cmd, true)) == 0 {
				continue
			}
			result, problem := p.execute(&cmd)
			post := map[string]any{"commandId": cmd.ID, "ok": problem == nil}
			if problem == nil {
				post["result"] = result
			} else {
				post["error"] = problem
			}
			p.request(ctx, http.MethodPost, "/preview/sessions/"+p.session+"/results", "", p.csrfValue(), post, nil, false)
			handled = true
			break
		}
		if handled {
			continue
		}
		select {
		case <-p.stop:
			return
		case <-ctx.Done():
			return
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// execute mirrors PreviewDebugger.execute for the commands this test drives.
func (p *uiWirePage) execute(cmd *uiWireCommand) (any, map[string]any) {
	p.mu.Lock()
	defer p.mu.Unlock()
	fail := func(code, message string, retryable bool) (any, map[string]any) {
		return nil, map[string]any{"code": code, "message": message, "retryable": retryable}
	}
	switch cmd.Command {
	case "snapshot":
		if p.commit == nil {
			return fail(httpx.CodeUnavailable, "No UI tree committed yet", true)
		}
		p.refs = map[string]*uiWireNode{}
		return map[string]any{"instanceId": p.commit.InstanceID, "revision": p.commit.Revision,
			"elements": p.elements(p.commit.Root)}, nil
	case "tap":
		ref, _ := cmd.Args["ref"].(string)
		node := p.refs[ref]
		if p.commit == nil || node == nil {
			return fail(httpx.CodeStaleRevision, "ref is stale; take a new snapshot", false)
		}
		handler, _ := node.Props["onPress"].(string)
		if handler == "" {
			return fail(httpx.CodeUnavailable, fmt.Sprintf("Node '%s' has no press handler", node.Type), false)
		}
		raw, _ := json.Marshal(map[string]any{"type": "ui.event", "instanceId": p.commit.InstanceID,
			"revision": p.commit.Revision, "nodeId": node.ID, "eventType": "press", "handlerId": handler})
		literal, _ := json.Marshal(string(raw))
		p.mu.Unlock()
		err := p.eval("event.js", "globalThis.__smushGuest.receive("+string(literal)+");")
		p.mu.Lock()
		if err != nil {
			return fail(httpx.CodeInternal, err.Error(), false)
		}
		p.drainLocked()
		return map[string]any{"tapped": true, "nodeId": node.ID}, nil
	case "logs":
		return map[string]any{"logs": append([]map[string]any(nil), p.logs...)}, nil
	case "screenshot":
		// Screenshots are captured by Playwright from outside the preview frame;
		// this stand-in has no browser, so it reports what the driver reports on
		// failure instead of inventing a picture.
		return fail(httpx.CodeUnavailable, "screenshot requires a browser page: no Playwright driver is attached", true)
	default:
		return fail(httpx.CodeUnavailable, "command "+cmd.Command+" is not implemented by this test page", true)
	}
}

var uiWireRoles = map[string]string{"Button": "button", "NavigationLink": "button", "TextInput": "textbox",
	"Toggle": "switch", "Text": "text", "Image": "image", "Icon": "image"}

// elements walks the committed tree in document order and assigns refs that keep
// advancing per snapshot, as the real debugger does (inferRole/inferLabel).
func (p *uiWirePage) elements(root *uiWireNode) []any {
	out := []any{}
	var visit func(node uiWireNode)
	visit = func(node uiWireNode) {
		if hidden, _ := node.Props["hidden"].(bool); hidden {
			return
		}
		p.refSeq++
		ref := fmt.Sprintf("e%d", p.refSeq)
		copied := node
		p.refs[ref] = &copied
		role, ok := uiWireRoles[node.Type]
		if !ok {
			role = strings.ToLower(node.Type)
		}
		label := ""
		for _, key := range []string{"accessibilityLabel", "label", "text", "title", "placeholder", "name", "asset"} {
			if s, ok := node.Props[key].(string); ok && s != "" {
				label = s
				break
			}
		}
		el := map[string]any{"ref": ref, "role": role, "label": label,
			"bounds": map[string]any{"x": 0, "y": 0, "w": 0, "h": 0}}
		if id, ok := node.Props["testId"].(string); ok && id != "" {
			el["testId"] = id
		}
		out = append(out, el)
		for _, child := range node.Children {
			visit(child)
		}
	}
	if root != nil {
		visit(*root)
	}
	return out
}

// request performs a page-side HTTP call. Recorded responses (guest-facing GETs)
// are kept for the redaction sweep; the driver-token and redeem bodies are not,
// because they legitimately carry the one-time driver token, the CSRF token and
// the console URL and are never shown to the guest or the agent.
func (p *uiWirePage) request(ctx context.Context, method, path, bearer, csrf string, body, out any, record bool) []byte {
	p.t.Helper()
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			p.t.Fatalf("encode %s %s: %v", method, path, err)
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, p.base+"/api/v1"+path, reader)
	if err != nil {
		p.t.Fatalf("request %s %s: %v", method, path, err)
	}
	req.Header.Set("Accept", "application/json")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	if cookie := p.cookieValue(); cookie != "" {
		req.Header.Set("Cookie", "smush_session="+cookie)
	}
	if csrf != "" {
		req.Header.Set("X-CSRF-Token", csrf)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := p.client.Do(req)
	if err != nil {
		p.t.Errorf("preview page %s %s: %v", method, path, err)
		return nil
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		p.t.Errorf("preview page reads %s %s: %v", method, path, err)
		return nil
	}
	for _, c := range resp.Cookies() {
		if c.Name == "smush_session" && c.Value != "" {
			p.mu.Lock()
			p.cookie = c.Value
			p.mu.Unlock()
		}
	}
	if resp.StatusCode == http.StatusNoContent || resp.StatusCode/100 != 2 {
		if resp.StatusCode/100 != 2 {
			p.t.Errorf("preview page %s %s: %d: %s", method, path, resp.StatusCode, raw)
		}
		return nil
	}
	if record {
		p.mu.Lock()
		p.raw[method+" "+strings.Split(path, "?")[0]] = string(raw)
		p.mu.Unlock()
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			p.t.Fatalf("preview page %s %s: %s: %v", method, path, raw, err)
		}
	}
	return raw
}

func (p *uiWirePage) cookieValue() string { p.mu.Lock(); defer p.mu.Unlock(); return p.cookie }
func (p *uiWirePage) csrfValue() string   { p.mu.Lock(); defer p.mu.Unlock(); return p.csrf }
func (p *uiWirePage) committed() bool     { p.mu.Lock(); defer p.mu.Unlock(); return p.commit != nil }

// credentials and payloads feed the AC-17 redaction sweep.
func (p *uiWirePage) credentials() (cookie, csrf, driver string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.cookie, p.csrf, p.driver
}

func (p *uiWirePage) payloads() map[string]string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return maps.Clone(p.raw)
}

// shutdown stops the page loop and closes the QuickJS runtime through it.
func (p *uiWirePage) shutdown() {
	select {
	case <-p.stop:
	default:
		close(p.stop)
	}
	select {
	case <-p.done:
	case <-time.After(30 * time.Second):
	}
}
