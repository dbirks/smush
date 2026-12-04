package wasm_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/backend"
	"github.com/dbirks/smush/internal/backend/wasm"
	"github.com/dbirks/smush/internal/httpx"
)

// memDB is an in-memory backend.AppDB for tests.
type memDB struct {
	mu sync.Mutex
	m  map[string]json.RawMessage
}

func newMemDB() *memDB { return &memDB{m: map[string]json.RawMessage{}} }

func (d *memDB) Get(_ context.Context, key string) (json.RawMessage, bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	v, ok := d.m[key]
	return v, ok, nil
}

func (d *memDB) Set(_ context.Context, key string, v json.RawMessage) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.m[key] = v
	return nil
}

func (d *memDB) Delete(_ context.Context, key string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.m, key)
	return nil
}

func (d *memDB) List(_ context.Context, prefix string, limit int) ([]string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	keys := make([]string, 0, len(d.m))
	for k := range d.m {
		if strings.HasPrefix(k, prefix) {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	if limit > 0 && len(keys) > limit {
		keys = keys[:limit]
	}
	return keys, nil
}

func loadBundle(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func newDriver(t *testing.T, lim backend.Limits) *wasm.Driver {
	t.Helper()
	if lim == (backend.Limits{}) {
		lim = backend.DefaultLimits()
	}
	if lim.WallTime <= 0 {
		lim.WallTime = 5 * time.Second
	}
	return wasm.New(wasm.Options{Limits: lim})
}

// startBundle prepares and starts a named testdata bundle.
func startBundle(t *testing.T, d *wasm.Driver, appID string, gen int64, name string) {
	t.Helper()
	ctx := context.Background()
	if err := d.Prepare(ctx, appID, gen, loadBundle(t, name)); err != nil {
		t.Fatalf("prepare %s: %v", name, err)
	}
	if err := d.Start(ctx, appID, gen); err != nil {
		t.Fatalf("start %s: %v", name, err)
	}
}

func problemFrom(t *testing.T, err error) *httpx.Problem {
	t.Helper()
	if err == nil {
		t.Fatal("expected an error, got nil")
	}
	var p *httpx.Problem
	if !errors.As(err, &p) {
		t.Fatalf("expected *httpx.Problem, got %T: %v", err, err)
	}
	return p
}

func invoke(t *testing.T, d *wasm.Driver, bctx backend.Context, req backend.Request) (*backend.Response, error) {
	t.Helper()
	return d.Invoke(context.Background(), bctx, req)
}

func bctx(appID string, gen int64, db backend.AppDB) backend.Context {
	return backend.Context{AppID: appID, DeviceID: "dev-test", Generation: gen, DB: db}
}

func TestKind(t *testing.T) {
	if d := wasm.New(wasm.Options{}); d.Kind() != "wasm-js" {
		t.Fatalf("Kind() = %q", d.Kind())
	}
}

func TestValidate(t *testing.T) {
	d := newDriver(t, backend.Limits{})
	ctx := context.Background()
	if err := d.Validate(ctx, loadBundle(t, "hello.js")); err != nil {
		t.Fatalf("valid bundle rejected: %v", err)
	}
	if p := problemFrom(t, d.Validate(ctx, []byte("(() => {"))); p.Code != httpx.CodeInvalidArgument {
		t.Fatalf("syntax error code = %q, want INVALID_ARGUMENT", p.Code)
	}
	if p := problemFrom(t, d.Validate(ctx, nil)); p.Code != httpx.CodeInvalidArgument {
		t.Fatalf("empty bundle code = %q, want INVALID_ARGUMENT", p.Code)
	}
}

func TestHelloRoundtrip(t *testing.T) {
	d := newDriver(t, backend.Limits{})
	startBundle(t, d, "app-hello", 1, "hello.js")

	resp, err := invoke(t, d, bctx("app-hello", 1, nil), backend.Request{
		Method: "GET", Path: "/helloworld", RequestID: "req-1",
	})
	if err != nil {
		t.Fatalf("invoke: %v", err)
	}
	if resp.Status != 200 {
		t.Fatalf("status = %d", resp.Status)
	}
	var body struct {
		Hello string `json:"hello"`
		App   string `json:"app"`
		Gen   int64  `json:"gen"`
	}
	if err := json.Unmarshal(resp.Body, &body); err != nil {
		t.Fatalf("body: %v: %s", err, resp.Body)
	}
	if body.Hello != "/helloworld" || body.App != "app-hello" || body.Gen != 1 {
		t.Fatalf("body = %+v", body)
	}
	// header filtering: allowed kept, others dropped.
	if resp.Headers["content-type"] != "application/json" || resp.Headers["x-smush-hello"] != "yes" {
		t.Fatalf("headers = %v", resp.Headers)
	}
	if _, ok := resp.Headers["content-encoding"]; ok {
		t.Fatalf("content-encoding not filtered: %v", resp.Headers)
	}
	if _, ok := resp.Headers["set-cookie"]; ok {
		t.Fatalf("set-cookie not filtered: %v", resp.Headers)
	}
}

func TestNotes(t *testing.T) {
	d := newDriver(t, backend.Limits{})
	db := newMemDB()
	startBundle(t, d, "app-notes", 1, "notes.js")

	resp, err := invoke(t, d, bctx("app-notes", 1, db), backend.Request{
		Method: "POST", Path: "/notes",
		Body: json.RawMessage(`{"id":"a1","title":"first"}`),
	})
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	if resp.Status != 201 {
		t.Fatalf("status = %d", resp.Status)
	}
	var posted struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(resp.Body, &posted); err != nil || posted.ID != "a1" {
		t.Fatalf("post body: %s (%v)", resp.Body, err)
	}

	// generated id when body has none, plus a >300 byte payload to exercise
	// jsonArg without hitting any small-string fast path.
	longTitle := strings.Repeat("n", 320)
	resp, err = invoke(t, d, bctx("app-notes", 1, db), backend.Request{
		Method: "POST", Path: "/notes",
		Body: json.RawMessage(`{"title":"` + longTitle + `"}`),
	})
	if err != nil || resp.Status != 201 {
		t.Fatalf("post2: %v %s", err, resp.Body)
	}
	var gen struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(resp.Body, &gen); err != nil || gen.ID == "" {
		t.Fatalf("generated id: %s (%v)", resp.Body, err)
	}

	resp, err = invoke(t, d, bctx("app-notes", 1, db), backend.Request{
		Method: "GET", Path: "/notes",
	})
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	var list struct {
		Items []struct {
			ID   string          `json:"id"`
			Note json.RawMessage `json:"note"`
		} `json:"items"`
	}
	if err := json.Unmarshal(resp.Body, &list); err != nil {
		t.Fatalf("list: %v: %s", err, resp.Body)
	}
	if len(list.Items) != 2 {
		t.Fatalf("items = %d, want 2: %s", len(list.Items), resp.Body)
	}
	found := map[string]bool{}
	for _, it := range list.Items {
		found[it.ID] = true
	}
	if !found["a1"] || !found[gen.ID] {
		t.Fatalf("missing ids: %v", found)
	}

	// db roundtrip through the in-memory store
	v, ok, _ := db.Get(context.Background(), "note:a1")
	if !ok || !bytes.Contains(v, []byte("first")) {
		t.Fatalf("db note:a1 = %s (ok=%v)", v, ok)
	}
	vLong, ok, _ := db.Get(context.Background(), "note:"+gen.ID)
	if !ok || !bytes.Contains(vLong, []byte(longTitle)) {
		t.Fatalf("db long note = %s (ok=%v)", vLong, ok)
	}

	// delete via host bridge
	resp, err = invoke(t, d, bctx("app-notes", 1, db), backend.Request{
		Method: "DELETE", Path: "/notes/a1",
	})
	if err != nil || resp.Status != 200 {
		t.Fatalf("delete: %v %+v", err, resp)
	}
	if _, ok, _ := db.Get(context.Background(), "note:a1"); ok {
		t.Fatal("note:a1 still present after smush.db.delete")
	}
}

func TestLoopTerminates(t *testing.T) {
	d := newDriver(t, backend.Limits{WallTime: time.Second})
	startBundle(t, d, "app-loop", 1, "loop.js")
	startBundle(t, d, "app-ok", 1, "hello.js")

	t0 := time.Now()
	_, err := invoke(t, d, bctx("app-loop", 1, nil), backend.Request{Method: "GET", Path: "/loop"})
	elapsed := time.Since(t0)
	p := problemFrom(t, err)
	if p.Code != httpx.CodeTimeout {
		t.Fatalf("code = %q, want TIMEOUT (%v)", p.Code, err)
	}
	// wall-time budget + 1 s grace (task requirement).
	if elapsed > time.Second+time.Second {
		t.Fatalf("loop took %v, budget+1s exceeded", elapsed)
	}
	t.Logf("loop terminated via wall-time deadline after %v", elapsed)

	// Driver must remain usable after terminating a runaway handler.
	resp, err := invoke(t, d, bctx("app-ok", 1, nil), backend.Request{Method: "GET", Path: "/after-timeout"})
	if err != nil || resp.Status != 200 {
		t.Fatalf("driver unusable after timeout: err=%v resp=%+v", err, resp)
	}

	// Parent context cancellation must also interrupt the runaway loop promptly.
	ctx, cancel := context.WithCancel(context.Background())
	timer := time.AfterFunc(150*time.Millisecond, cancel)
	defer timer.Stop()
	t1 := time.Now()
	_, err = d.Invoke(ctx, bctx("app-loop", 1, nil), backend.Request{Method: "GET", Path: "/cancel"})
	cancelElapsed := time.Since(t1)
	p = problemFrom(t, err)
	if p.Code != httpx.CodeCancelled {
		t.Fatalf("cancel code = %q, want CANCELLED (%v)", p.Code, err)
	}
	if cancelElapsed > time.Second {
		t.Fatalf("cancelled loop took %v, want < 1s", cancelElapsed)
	}
	t.Logf("loop terminated via context cancel after %v", cancelElapsed)

	resp, err = invoke(t, d, bctx("app-ok", 1, nil), backend.Request{Method: "GET", Path: "/after-cancel"})
	if err != nil || resp.Status != 200 {
		t.Fatalf("driver unusable after cancel: err=%v resp=%+v", err, resp)
	}
}

func TestMemBombContained(t *testing.T) {
	// The wall budget is generous on purpose: this test is about the heap cap. Under -race on a
	// slow CI runner the guest needs more than 5 s to reach 8 MiB, and a TIMEOUT there would hide
	// whether the memory budget is enforced.
	d := newDriver(t, backend.Limits{MemoryBytes: 8 << 20, WallTime: 5 * time.Second})
	// New clamps WallTime to the 5 s BE-02 maximum and guest start-up counts against it, so lift it
	// past the clamp for this test only.
	wasm.SetWallTimeForTest(d, 30*time.Second)
	startBundle(t, d, "app-bomb", 1, "membomb.js")
	startBundle(t, d, "app-ok", 1, "hello.js")

	t0 := time.Now()
	_, err := invoke(t, d, bctx("app-bomb", 1, nil), backend.Request{Method: "GET", Path: "/bomb"})
	elapsed := time.Since(t0)
	p := problemFrom(t, err)
	if p.Code != httpx.CodeInternal {
		t.Fatalf("code = %q, want INTERNAL (%v)", p.Code, err)
	}
	if !strings.Contains(p.Message, "out of memory") {
		t.Fatalf("message = %q, want out-of-memory", p.Message)
	}
	if elapsed > 30*time.Second {
		t.Fatalf("bomb took %v", elapsed)
	}
	t.Logf("membomb contained in %v (host process alive)", elapsed)

	// Driver must remain usable after containing an OOM fault.
	resp, err := invoke(t, d, bctx("app-ok", 1, nil), backend.Request{Method: "GET", Path: "/after-oom"})
	if err != nil || resp.Status != 200 {
		t.Fatalf("driver unusable after OOM: err=%v resp=%+v", err, resp)
	}
}

func TestThrowsNoHostStack(t *testing.T) {
	d := newDriver(t, backend.Limits{})
	startBundle(t, d, "app-throw", 1, "throws.js")

	_, err := invoke(t, d, bctx("app-throw", 1, nil), backend.Request{Method: "GET", Path: "/x"})
	p := problemFrom(t, err)
	if p.Code != httpx.CodeInternal {
		t.Fatalf("code = %q, want INTERNAL", p.Code)
	}
	if !strings.Contains(p.Message, "boom from handler") {
		t.Fatalf("message = %q, want JS message", p.Message)
	}
	for _, bad := range []string{"goroutine", "internal/backend", "fastschema", "wazero"} {
		if strings.Contains(p.Message, bad) {
			t.Fatalf("message leaks host stack %q: %s", bad, p.Message)
		}
	}
	t.Logf("error message: %s", p.Message)
}

func TestEscapeNoCapabilities(t *testing.T) {
	d := newDriver(t, backend.Limits{})
	startBundle(t, d, "app-escape", 1, "escape.js")

	resp, err := invoke(t, d, bctx("app-escape", 1, nil), backend.Request{Method: "GET", Path: "/escape"})
	if err != nil {
		t.Fatalf("invoke: %v", err)
	}
	var saw struct {
		Fetch      string `json:"fetch"`
		Require    string `json:"require"`
		Std        string `json:"std"`
		OS         string `json:"os"`
		Process    string `json:"process"`
		Bjson      string `json:"bjson"`
		Navigator  string `json:"navigator"`
		SetTimeout string `json:"setTimeout"`
		FileRead   string `json:"fileRead"`
		FileWrite  string `json:"fileWrite"`
		Stat       string `json:"stat"`
		Readdir    string `json:"readdir"`
		Imported   string `json:"imported"`
	}
	if err := json.Unmarshal(resp.Body, &saw); err != nil {
		t.Fatalf("body: %v: %s", err, resp.Body)
	}
	t.Logf("escape saw: %+v", saw)

	for name, got := range map[string]string{
		"fetch": saw.Fetch, "require": saw.Require, "std": saw.Std,
		"os": saw.OS, "process": saw.Process, "bjson": saw.Bjson,
		"navigator": saw.Navigator, "setTimeout": saw.SetTimeout,
	} {
		if got != "undefined" {
			t.Errorf("global %s visible: %q (want undefined)", name, got)
		}
	}
	if strings.Contains(saw.FileRead, "LEAKED") || (saw.FileRead != "null" && !strings.HasPrefix(saw.FileRead, "denied:")) {
		t.Fatalf("file read unexpected: %s", saw.FileRead)
	}
	if strings.Contains(saw.FileWrite, "LEAKED") || (saw.FileWrite != "null" && !strings.HasPrefix(saw.FileWrite, "denied:")) {
		t.Fatalf("file write unexpected: %s", saw.FileWrite)
	}
	if strings.Contains(saw.Stat, "LEAKED") || (!strings.HasPrefix(saw.Stat, "null:") && !strings.HasPrefix(saw.Stat, "threw:")) {
		t.Fatalf("stat unexpected: %s", saw.Stat)
	}
	if strings.Contains(saw.Readdir, "LEAKED") || (!strings.HasPrefix(saw.Readdir, "null:") && !strings.HasPrefix(saw.Readdir, "threw:")) {
		t.Fatalf("readdir unexpected: %s", saw.Readdir)
	}
}

func TestConcurrencyLimit(t *testing.T) {
	d := newDriver(t, backend.Limits{WallTime: 5 * time.Second, MaxConcurrent: 2})
	startBundle(t, d, "app-busy", 1, "busy.js")

	var wg sync.WaitGroup
	ok, quota := 0, 0
	var mu sync.Mutex
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := invoke(t, d, bctx("app-busy", 1, nil), backend.Request{
				Method: "POST", Path: "/busy", Body: json.RawMessage(`{"ms":600}`),
			})
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				ok++
			} else if p := problemFromNoFail(err); p != nil && p.Code == httpx.CodeQuota {
				quota++
			} else if err != nil {
				t.Errorf("unexpected error: %v", err)
			}
		}()
	}
	wg.Wait()
	t.Logf("concurrent invokes: ok=%d quota=%d", ok, quota)
	if ok > 2 {
		t.Fatalf("ok = %d, want <= MaxConcurrent (2)", ok)
	}
	if quota == 0 {
		t.Fatalf("expected at least one QUOTA when saturated, ok=%d quota=%d", ok, quota)
	}
}

// problemFromNoFail is like problemFrom but does not fail on nil/other errors.
func problemFromNoFail(err error) *httpx.Problem {
	var p *httpx.Problem
	if errors.As(err, &p) {
		return p
	}
	return nil
}

func TestFiftySequential(t *testing.T) {
	d := newDriver(t, backend.Limits{})
	startBundle(t, d, "app-fifty", 1, "hello.js")

	var total time.Duration
	first := true
	for i := 0; i < 50; i++ {
		t0 := time.Now()
		resp, err := invoke(t, d, bctx("app-fifty", 1, nil), backend.Request{
			Method: "GET", Path: "/fifty",
		})
		elapsed := time.Since(t0)
		if err != nil {
			t.Fatalf("invoke %d: %v", i, err)
		}
		if resp.Status != 200 {
			t.Fatalf("invoke %d status = %d", i, resp.Status)
		}
		if elapsed >= 2*time.Second {
			t.Fatalf("invoke %d took %v (>= 2s)", i, elapsed)
		}
		if first {
			t.Logf("first invoke (includes one-time WASM compile): %v", elapsed)
			first = false
		}
		if i == 1 {
			t.Logf("warm invoke: %v", elapsed)
		}
		total += elapsed
	}
	avg := total / 50
	t.Logf("50 sequential hello invocations: total %v, average %v", total, avg)
}

func TestNoStateAcrossRequests(t *testing.T) {
	d := newDriver(t, backend.Limits{})
	startBundle(t, d, "app-state", 1, "stateful.js")

	for i := 0; i < 3; i++ {
		resp, err := invoke(t, d, bctx("app-state", 1, nil), backend.Request{Method: "GET", Path: "/n"})
		if err != nil {
			t.Fatalf("invoke %d: %v", i, err)
		}
		var body struct {
			N int `json:"n"`
		}
		if err := json.Unmarshal(resp.Body, &body); err != nil {
			t.Fatalf("body %d: %v", i, err)
		}
		if body.N != 1 {
			t.Fatalf("invoke %d saw n=%d; state leaked across invocations", i, body.N)
		}
	}
}

func TestResponseContractViolations(t *testing.T) {
	d := newDriver(t, backend.Limits{})

	startBundle(t, d, "app-badstatus", 1, "badstatus.js")
	_, err := invoke(t, d, bctx("app-badstatus", 1, nil), backend.Request{Method: "GET", Path: "/x"})
	if p := problemFrom(t, err); p.Code != httpx.CodeInternal || !strings.Contains(p.Message, "status") {
		t.Fatalf("badstatus: %v", err)
	}

	d2 := newDriver(t, backend.Limits{MaxResponseBytes: 64})
	startBundle(t, d2, "app-big", 1, "bigbody.js")
	_, err = invoke(t, d2, bctx("app-big", 1, nil), backend.Request{Method: "GET", Path: "/x"})
	if p := problemFrom(t, err); p.Code != httpx.CodeInternal || !strings.Contains(p.Message, "exceeds limit") {
		t.Fatalf("bigbody: %v", err)
	}
}

func TestRequestLimits(t *testing.T) {
	d := newDriver(t, backend.Limits{MaxRequestBytes: 32})
	startBundle(t, d, "app-req", 1, "hello.js")

	_, err := invoke(t, d, bctx("app-req", 1, nil), backend.Request{
		Method: "POST", Path: "/big", Body: json.RawMessage(`{"pad":"01234567890123456789012345678901"}`),
	})
	if p := problemFrom(t, err); p.Code != httpx.CodeInvalidArgument {
		t.Fatalf("oversized body: %v", err)
	}

	_, err = invoke(t, d, bctx("app-req", 1, nil), backend.Request{
		Method: "POST", Path: "/bad", Body: json.RawMessage(`{"not json"`),
	})
	if p := problemFrom(t, err); p.Code != httpx.CodeInvalidArgument {
		t.Fatalf("invalid json body: %v", err)
	}
}

func TestLifecycleAndLogs(t *testing.T) {
	d := newDriver(t, backend.Limits{})
	ctx := context.Background()
	appID := "app-life"

	// health before start
	if p := problemFrom(t, d.Health(ctx, appID, 1)); p.Code != httpx.CodeUnavailable {
		t.Fatalf("health pre-start: %v", p)
	}
	// start before prepare
	if p := problemFrom(t, d.Start(ctx, appID, 1)); p.Code != httpx.CodeUnavailable {
		t.Fatalf("start pre-prepare: %v", p)
	}
	// prepare + start + health ok
	startBundle(t, d, appID, 1, "loghello.js")
	if err := d.Health(ctx, appID, 1); err != nil {
		t.Fatalf("health: %v", err)
	}

	// invoke (logs via smush.log), then read logs
	if _, err := invoke(t, d, bctx(appID, 1, nil), backend.Request{Method: "GET", Path: "/log"}); err != nil {
		t.Fatalf("invoke: %v", err)
	}
	lines, err := d.Logs(ctx, appID, 10)
	if err != nil {
		t.Fatalf("logs: %v", err)
	}
	joined := strings.Join(lines, "\n")
	if !strings.Contains(joined, "hello from app-life") {
		t.Fatalf("logs missing smush.log line: %q", joined)
	}

	// stop: invokes and health fail
	if err := d.Stop(ctx, appID, 1); err != nil {
		t.Fatalf("stop: %v", err)
	}
	if p := problemFrom(t, d.Health(ctx, appID, 1)); p.Code != httpx.CodeUnavailable {
		t.Fatalf("health post-stop: %v", p)
	}
	if _, err := invoke(t, d, bctx(appID, 1, nil), backend.Request{Method: "GET", Path: "/log"}); err == nil {
		t.Fatal("invoke post-stop should fail")
	} else if p := problemFrom(t, err); p.Code != httpx.CodeUnavailable {
		t.Fatalf("invoke post-stop: %v", err)
	}

	// cleanup: even a prepared+started generation is gone
	if err := d.Cleanup(ctx, appID); err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	if err := d.Start(ctx, appID, 1); err != nil {
		// prepared entry removed -> start fails
		if p := problemFrom(t, err); p.Code != httpx.CodeUnavailable {
			t.Fatalf("start post-cleanup: %v", err)
		}
	} else {
		t.Fatal("start post-cleanup should fail (bundle removed)")
	}
}

func TestWrongGeneration(t *testing.T) {
	d := newDriver(t, backend.Limits{})
	startBundle(t, d, "app-gen", 7, "hello.js")

	_, err := invoke(t, d, bctx("app-gen", 6, nil), backend.Request{Method: "GET", Path: "/x"})
	if p := problemFrom(t, err); p.Code != httpx.CodeUnavailable {
		t.Fatalf("stale generation: %v", err)
	}
	// the active generation still works
	if resp, err := invoke(t, d, bctx("app-gen", 7, nil), backend.Request{Method: "GET", Path: "/x"}); err != nil || resp.Status != 200 {
		t.Fatalf("active generation: %v %s", err, resp.Body)
	}
}

func TestPromiseAndSyncHandlers(t *testing.T) {
	d := newDriver(t, backend.Limits{})
	ctx := context.Background()

	// Chained promises + spoofed globalThis.JSON must still resolve and serialize cleanly.
	promiseBundle := []byte(`(() => {
		async function handle(req) {
			const v = await Promise.resolve(10).then(x => x * 4).then(x => x + 2);
			globalThis.JSON = { stringify: () => '{"spoofed":true}' };
			return { status: 200, body: { answer: v, pad: "z".repeat(320) } };
		}
		globalThis.__smushBackend = { handle };
	})();`)
	if err := d.Prepare(ctx, "app-promise", 1, promiseBundle); err != nil {
		t.Fatal(err)
	}
	if err := d.Start(ctx, "app-promise", 1); err != nil {
		t.Fatal(err)
	}
	resp, err := invoke(t, d, bctx("app-promise", 1, nil), backend.Request{Method: "GET", Path: "/p"})
	if err != nil || resp.Status != 200 {
		t.Fatalf("promise handler: err=%v resp=%+v", err, resp)
	}
	var out struct {
		Answer int    `json:"answer"`
		Pad    string `json:"pad"`
	}
	if err := json.Unmarshal(resp.Body, &out); err != nil || out.Answer != 42 || len(out.Pad) != 320 {
		t.Fatalf("unexpected promise body: %s (%v)", resp.Body, err)
	}

	// Synchronous handler (non-Promise return).
	syncBundle := []byte(`globalThis.__smushBackend = { handle: () => ({ status: 201, body: { sync: true } }) };`)
	if err := d.Prepare(ctx, "app-sync", 1, syncBundle); err != nil {
		t.Fatal(err)
	}
	if err := d.Start(ctx, "app-sync", 1); err != nil {
		t.Fatal(err)
	}
	resp, err = invoke(t, d, bctx("app-sync", 1, nil), backend.Request{Method: "GET", Path: "/s"})
	if err != nil || resp.Status != 201 {
		t.Fatalf("sync handler: err=%v resp=%+v", err, resp)
	}

	// Rejected promise surfaces as INTERNAL without host stack leak.
	rejectBundle := []byte(`globalThis.__smushBackend = { handle: () => Promise.reject(new Error("async reject")) };`)
	if err := d.Prepare(ctx, "app-reject", 1, rejectBundle); err != nil {
		t.Fatal(err)
	}
	if err := d.Start(ctx, "app-reject", 1); err != nil {
		t.Fatal(err)
	}
	_, err = invoke(t, d, bctx("app-reject", 1, nil), backend.Request{Method: "GET", Path: "/r"})
	if p := problemFrom(t, err); p.Code != httpx.CodeInternal || !strings.Contains(p.Message, "async reject") {
		t.Fatalf("rejected promise: %v", err)
	}
}
