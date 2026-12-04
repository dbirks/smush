package oci

// Argv-level tests for the rootless OCI driver: podman is replaced by
// testdata/fake-podman.sh through Config.Binary, which records argv and answers
// with canned output. This covers the command construction in
// Start/Stop/Logs/Cleanup/Health/Invoke, the security policy the driver must
// enforce, and its failure handling, without a podman daemon or containers.

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/backend"
	"github.com/dbirks/smush/internal/httpx"
)

const (
	shimID  = "01234567-89ab-cdef-0123-456789abcdef"
	shimGen = int64(1)
	shimKey = "smush-" + shimID + "-g1"
)

func shimImage() string { return "example.test/app@sha256:" + strings.Repeat("a", 64) }

var shimEnvDefaults = map[string]string{
	"FAKE_PODMAN_ROOTLESS": "1", "FAKE_PODMAN_INFO": "", "FAKE_PODMAN_FAIL": "",
	"FAKE_PODMAN_PORT": "127.0.0.1:18080", "FAKE_PODMAN_LOGS": "", "FAKE_PODMAN_EXISTS": "1",
}

// fakePodman installs the shim as the driver binary and exposes its argv log.
type fakePodman struct {
	t   *testing.T
	bin string
	log string
}

func newFakePodman(t *testing.T) *fakePodman {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "fake-podman.sh"))
	if err != nil {
		t.Fatalf("read shim: %v", err)
	}
	dir := t.TempDir()
	// Copy the script so the run does not depend on the checked-in exec bit and
	// can never mutate the committed fixture.
	bin := filepath.Join(dir, "podman")
	if err := os.WriteFile(bin, data, 0o755); err != nil {
		t.Fatalf("install shim: %v", err)
	}
	f := &fakePodman{t: t, bin: bin, log: filepath.Join(dir, "argv.log")}
	t.Setenv("FAKE_PODMAN_LOG", f.log)
	for k, v := range shimEnvDefaults {
		t.Setenv(k, v)
	}
	return f
}

func (f *fakePodman) driver(cfg Config) *Driver {
	f.t.Helper()
	cfg.Binary = f.bin
	d := New(cfg)
	if d.binary == "" {
		f.t.Fatalf("shim %s is not executable", f.bin)
	}
	return d
}

// set changes the shim's canned behaviour until the enclosing test ends.
func (f *fakePodman) set(key, value string) { f.t.Helper(); f.t.Setenv(key, value) }

// reset forgets the invocations recorded so far.
func (f *fakePodman) reset() { f.t.Helper(); _ = os.Remove(f.log) }

// prepare and start register/activate a deployment, hiding the ceremony.
func (f *fakePodman) prepare(d *Driver, gen int64) {
	f.t.Helper()
	if err := d.Prepare(context.Background(), shimID, gen, []byte(shimImage())); err != nil {
		f.t.Fatalf("prepare g%d: %v", gen, err)
	}
}

func (f *fakePodman) start(d *Driver, gen int64) {
	f.t.Helper()
	if err := d.Start(context.Background(), shimID, gen); err != nil {
		f.t.Fatalf("start g%d: %v", gen, err)
	}
}

// calls returns one argv slice per recorded invocation, in call order.
func (f *fakePodman) calls() [][]string {
	f.t.Helper()
	b, err := os.ReadFile(f.log)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		f.t.Fatalf("read argv log: %v", err)
	}
	var out [][]string
	lines := strings.Split(string(b), "\n")
	for len(lines) > 0 {
		if lines[0] == "" {
			lines = lines[1:]
			continue
		}
		n, err := strconv.Atoi(lines[0])
		if err != nil || n < 1 || len(lines) <= n {
			f.t.Fatalf("malformed argv record %q in %q", lines[0], string(b))
		}
		out = append(out, lines[1:1+n])
		lines = lines[1+n:]
	}
	return out
}

func callKey(args []string) string {
	if len(args) >= 2 {
		switch args[0] {
		case "container", "network", "volume":
			return args[0] + " " + args[1]
		}
	}
	return args[0]
}

// wantKeys asserts the exact ordered sequence of podman sub-commands, which
// also proves no extra command was run.
func (f *fakePodman) wantKeys(want ...string) {
	f.t.Helper()
	var got []string
	for _, c := range f.calls() {
		got = append(got, callKey(c))
	}
	if !reflect.DeepEqual(got, want) {
		f.t.Errorf("podman calls = %v (%q), want %v", got, f.calls(), want)
	}
}

func (f *fakePodman) counts() map[string]int {
	f.t.Helper()
	out := map[string]int{}
	for _, c := range f.calls() {
		out[callKey(c)]++
	}
	return out
}

// args returns the argv of the nth (0-based) invocation with the given key.
func (f *fakePodman) args(key string, n int) []string {
	f.t.Helper()
	seen := 0
	for _, c := range f.calls() {
		if callKey(c) == key {
			if seen == n {
				return c
			}
			seen++
		}
	}
	f.t.Fatalf("no %dth %q invocation among %v", n, key, f.calls())
	return nil
}

func wantProblem(t *testing.T, err error, code, substr string) *httpx.Problem {
	t.Helper()
	p, ok := err.(*httpx.Problem)
	if !ok {
		t.Fatalf("got %v (%T), want *httpx.Problem %s", err, err, code)
	}
	if p.Code != code {
		t.Fatalf("got code %s (%v), want %s", p.Code, err, code)
	}
	if substr != "" && !strings.Contains(p.Message, substr) {
		t.Errorf("message %q does not contain %q", p.Message, substr)
	}
	return p
}

func flagValue(args []string, flag string) (string, bool) {
	for i, a := range args {
		if a == flag && i+1 < len(args) {
			return args[i+1], true
		}
		if v, ok := strings.CutPrefix(a, flag+"="); ok {
			return v, true
		}
	}
	return "", false
}

func hasFlag(args []string, flag string) bool {
	for _, a := range args {
		if a == flag || strings.HasPrefix(a, flag+"=") {
			return true
		}
	}
	return false
}

// checkRunPolicy asserts the container launch flags required by the rootless
// policy, spelled out independently of runArgs() so a refactor that weakens one
// of them fails here even if the exact-argv check is edited.
func checkRunPolicy(t *testing.T, args []string, gen int64, memory, cpus, port string) {
	t.Helper()
	image := shimImage()
	want := []string{"run", "-d", "--name", "smush-" + shimID + "-g" + strconv.FormatInt(gen, 10),
		"--pull=never", "--read-only", "--tmpfs", "/tmp:rw,size=64m", "--cap-drop=all",
		"--security-opt=no-new-privileges", "--user", "65534:65534", "--pids-limit", "128",
		"--memory", memory, "--cpus", cpus, "--network", "smush-" + shimID,
		"--label", "smush.app=" + shimID, "--label", "smush.generation=" + strconv.FormatInt(gen, 10),
		"-v", "smush-data-" + shimID + ":/data:rw,Z", "-p", "127.0.0.1::" + port, image}
	if !reflect.DeepEqual(args, want) {
		t.Errorf("run argv mismatch\n got %q\nwant %q", args, want)
	}
	for _, bad := range []string{"--privileged", "--cap-add", "--net=host", "--network=host",
		"--pid=host", "--pid", "--uts=host", "--ipc=host", "--device", "--annotation"} {
		if hasFlag(args, bad) {
			t.Errorf("forbidden flag %s", bad)
		}
	}
	if v, ok := flagValue(args, "-p"); !ok || !strings.HasPrefix(v, "127.0.0.1::") {
		t.Errorf("publish = %q (present %v), want loopback with an ephemeral host port", v, ok)
	}
	if !hasFlag(args, "--read-only") || !hasFlag(args, "--cap-drop=all") {
		t.Error("root filesystem must be read-only and all capabilities dropped")
	}
	for _, w := range []struct{ flag, value string }{
		{"--security-opt", "no-new-privileges"}, // never seccomp/label overrides
		{"--network", "smush-" + shimID},        // app-private, never host/none
		{"--user", "65534:65534"},               // unprivileged nobody
		{"--pull", "never"},                     // no deploy-time image fetch
	} {
		if v, ok := flagValue(args, w.flag); !ok || v != w.value {
			t.Errorf("%s = %q (present %v), want %q", w.flag, v, ok, w.value)
		}
	}
	if got := args[len(args)-1]; got != image {
		t.Errorf("last argument = %q, want the digest-pinned image", got)
	}
	for _, a := range args[:len(args)-1] {
		if strings.HasPrefix(a, "example.test/app@sha256:") {
			t.Errorf("image must be the trailing positional argument, found %q", a)
		}
	}
}

// podmanStart is the call sequence a successful Start produces.
var podmanStart = []string{"info", "network exists", "network create", "run", "port", "rm"}

// upTo is the expected sequence through cmd (inclusive), plus extra calls.
func upTo(cmd string, extra ...string) []string {
	return append(append([]string{}, podmanStart[:slices.Index(podmanStart, cmd)+1]...), extra...)
}

func TestShimStartRunArgvPolicy(t *testing.T) {
	f := newFakePodman(t)
	d := f.driver(Config{})
	f.prepare(d, shimGen)
	f.reset()
	f.start(d, shimGen)
	// The app network is probed first, created internal-only when missing, and
	// only then is the container started and its published port looked up.
	f.wantKeys("info", "network exists", "network create", "run", "port")
	if got := f.args("network create", 0); !reflect.DeepEqual(got, []string{"network", "create", "--internal", "smush-" + shimID}) {
		t.Errorf("network create argv = %q, want an internal-only network", got)
	}
	checkRunPolicy(t, f.args("run", 0), shimGen, "32m", "1", "8080")
	if got := f.args("port", 0); !reflect.DeepEqual(got, []string{"port", shimKey, "8080/tcp"}) {
		t.Errorf("port argv = %q", got)
	}
	if dep := d.deployments[key(shimID, shimGen)]; dep == nil || dep.port != "127.0.0.1:18080" {
		t.Errorf("endpoint not recorded from podman port output: %+v", dep)
	}

	// Memory rounds up to whole MiB; cpu share, published port and generation
	// label come straight from the config.
	const gen = 7
	d = f.driver(Config{CPUs: 2.5, ContainerPort: 9999,
		Limits: backend.Limits{MemoryBytes: 8<<20 + 1, WallTime: time.Second, MaxConcurrent: 2}})
	f.prepare(d, gen)
	f.reset()
	f.start(d, gen)
	checkRunPolicy(t, f.args("run", 0), gen, "9m", "2.5", "9999")
}

func TestShimStartFailures(t *testing.T) {
	cases := []struct {
		name       string
		env        map[string]string
		needDeploy bool
		code       string
		msg        string
		keys       []string
		rollback   bool
		retryable  bool
	}{
		{name: "rootful podman is refused", env: map[string]string{"FAKE_PODMAN_ROOTLESS": "0"}, msg: "rootless", keys: upTo("info"), retryable: true},
		{name: "unparseable info is refused", env: map[string]string{"FAKE_PODMAN_INFO": "{"}, msg: "rootless", keys: upTo("info")},
		{name: "info command fails", env: map[string]string{"FAKE_PODMAN_FAIL": "info"}, msg: "info failed", keys: upTo("info")},
		{name: "run fails", needDeploy: true, env: map[string]string{"FAKE_PODMAN_FAIL": "run"}, msg: "run failed", keys: upTo("run")},
		// command() names only args[0], so two-word sub-commands report
		// "podman network failed"/"podman volume failed".
		{name: "network create fails", needDeploy: true, env: map[string]string{"FAKE_PODMAN_FAIL": "network create"}, msg: "network failed", keys: upTo("network create")},
		{name: "port lookup fails", needDeploy: true, env: map[string]string{"FAKE_PODMAN_FAIL": "port"}, msg: "port failed", keys: upTo("port", "rm"), rollback: true},
		{name: "published port is not loopback", needDeploy: true, env: map[string]string{"FAKE_PODMAN_PORT": "0.0.0.0:18080"}, msg: "invalid loopback port", keys: upTo("port", "rm"), rollback: true},
		{name: "published port is missing", needDeploy: true, env: map[string]string{"FAKE_PODMAN_PORT": ""}, msg: "invalid loopback port", keys: upTo("port", "rm"), rollback: true},
		{name: "published port is out of range", needDeploy: true, env: map[string]string{"FAKE_PODMAN_PORT": "127.0.0.1:99999"}, msg: "invalid podman port", keys: upTo("port", "rm"), rollback: true},
		{name: "published port is zero", needDeploy: true, env: map[string]string{"FAKE_PODMAN_PORT": "127.0.0.1:0"}, msg: "invalid podman port", keys: upTo("port", "rm"), rollback: true},
		{name: "generation not prepared", code: httpx.CodeNotFound, msg: "deployment not prepared", keys: upTo("info")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakePodman(t)
			d := f.driver(Config{})
			if tc.needDeploy {
				f.prepare(d, shimGen)
			}
			for k, v := range tc.env {
				f.set(k, v)
			}
			f.reset()
			code := tc.code
			if code == "" {
				code = httpx.CodeUnavailable
			}
			p := wantProblem(t, d.Start(context.Background(), shimID, shimGen), code, tc.msg)
			if tc.retryable && !p.Retryable {
				t.Errorf("%s must be retryable: %+v", p.Code, p)
			}
			if code == httpx.CodeUnavailable && httpx.Status(p.Code) != 503 {
				t.Errorf("UNAVAILABLE must map to 503, got %d", httpx.Status(p.Code))
			}
			f.wantKeys(tc.keys...) // also asserts nothing further was executed
			if tc.rollback && f.counts()["rm"] != 1 {
				t.Errorf("failed start must remove the container, rm calls = %d", f.counts()["rm"])
			}
			if dep := d.deployments[key(shimID, shimGen)]; dep != nil && dep.port != "" {
				t.Errorf("failed start must not publish an endpoint: %+v", dep)
			}
		})
	}

	t.Run("cancelled context reports TIMEOUT", func(t *testing.T) {
		f := newFakePodman(t)
		d := f.driver(Config{})
		f.prepare(d, shimGen)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		p := wantProblem(t, d.Start(ctx, shimID, shimGen), httpx.CodeTimeout, "")
		if !p.Retryable {
			t.Error("TIMEOUT must be retryable")
		}
		f.wantKeys("info")
	})
}

// Stop removes only the container: the volume, the app network and the
// deployment record survive, so a stopped generation can be started again. A
// failed removal keeps the endpoint so that Stop can be retried.
func TestShimStop(t *testing.T) {
	for _, tc := range []struct {
		fail     string
		wantErr  string
		wantPort string
	}{
		{wantPort: ""},
		{fail: "rm", wantErr: "rm failed", wantPort: "127.0.0.1:18080"},
	} {
		f := newFakePodman(t)
		f.set("FAKE_PODMAN_FAIL", tc.fail)
		d := f.driver(Config{DeleteVolumes: true}) // even with deletion enabled, Stop keeps data
		f.prepare(d, shimGen)
		f.start(d, shimGen)
		f.reset()
		err := d.Stop(context.Background(), shimID, shimGen)
		if tc.wantErr != "" {
			wantProblem(t, err, httpx.CodeUnavailable, tc.wantErr)
		} else if err != nil {
			t.Fatalf("stop: %v", err)
		}
		f.wantKeys("info", "rm")
		if got := f.args("rm", 0); !reflect.DeepEqual(got, []string{"rm", "-f", shimKey}) {
			t.Errorf("rm argv = %q", got)
		}
		for _, k := range []string{"volume rm", "network rm"} {
			if f.counts()[k] != 0 {
				t.Errorf("Stop must not issue %s (counts %v)", k, f.counts())
			}
		}
		if p := d.deployments[key(shimID, shimGen)]; p == nil || p.port != tc.wantPort {
			t.Errorf("deployment after Stop = %+v, want endpoint %q", p, tc.wantPort)
		}
	}
	// A bad id is rejected before podman runs, and a generation the driver never
	// tracked is still removed by name, which keeps Stop idempotent.
	f := newFakePodman(t)
	d := f.driver(Config{})
	wantProblem(t, d.Stop(context.Background(), "not-a-uuid", shimGen), httpx.CodeInvalidArgument, "invalid app UUID")
	f.wantKeys("info")
	f.reset()
	if err := d.Stop(context.Background(), shimID, 9); err != nil {
		t.Fatalf("stop unknown generation: %v", err)
	}
	f.wantKeys("info", "rm")
	if got := f.args("rm", 0); !reflect.DeepEqual(got, []string{"rm", "-f", "smush-" + shimID + "-g9"}) {
		t.Errorf("rm argv = %q", got)
	}
}

func TestShimLogs(t *testing.T) {
	f := newFakePodman(t)
	d := f.driver(Config{})
	for _, gen := range []int64{1, 2} {
		f.prepare(d, gen)
	}
	f.set("FAKE_PODMAN_LOGS", "one\ntwo")
	f.reset()
	// Two generations of two lines each, truncated to the newest three.
	lines, err := d.Logs(context.Background(), shimID, 3)
	if err != nil {
		t.Fatalf("logs: %v", err)
	}
	if want := []string{"two", "one", "two"}; !reflect.DeepEqual(lines, want) {
		t.Errorf("lines = %q, want %q", lines, want)
	}
	c := f.counts()
	if c["info"] != 1 || c["logs"] != 2 || len(c) != 2 {
		t.Fatalf("logs made %v, want one availability check and two log reads", c)
	}
	seen := map[string]bool{}
	for i := 0; i < 2; i++ {
		got := f.args("logs", i)
		want := []string{"logs", "--tail", "3", "smush-" + shimID + "-g"}
		if len(got) != 4 || !strings.HasPrefix(strings.Join(got, " "), strings.Join(want, " ")) {
			t.Errorf("logs argv = %q, want %q<gen>", got, want)
			continue
		}
		seen[got[3]] = true
	}
	for _, gen := range []int64{1, 2} {
		if n := "smush-" + shimID + "-g" + strconv.FormatInt(gen, 10); !seen[n] {
			t.Errorf("generation %d was not read (saw %v)", gen, seen)
		}
	}
	for _, limit := range []int{0, -1, 10001} {
		f.reset()
		_, err := d.Logs(context.Background(), shimID, limit)
		wantProblem(t, err, httpx.CodeInvalidArgument, "log limit")
		f.wantKeys("info") // the limit is validated before podman runs
	}
	f.set("FAKE_PODMAN_FAIL", "logs")
	_, err = d.Logs(context.Background(), shimID, 10)
	wantProblem(t, err, httpx.CodeUnavailable, "logs failed")

	// An unknown app id is rejected before podman is consulted.
	_, err = d.Logs(context.Background(), "not-a-uuid", 10)
	wantProblem(t, err, httpx.CodeInvalidArgument, "invalid app UUID")
}

func TestShimCleanup(t *testing.T) {
	cases := []struct {
		name     string
		delete   bool
		fail     string
		exists   string
		gens     int // deployments prepared first; zero also covers an unknown app
		wantErr  string
		contains map[string]int
	}{
		{name: "volumes preserved by default", gens: 2, contains: map[string]int{"info": 1, "rm": 2, "network rm": 1, "volume rm": 0}},
		{name: "volumes removed when enabled", delete: true, gens: 2, contains: map[string]int{"info": 1, "rm": 2, "network rm": 1, "volume rm": 1}},
		{name: "already gone is not an error", delete: true, gens: 2, fail: "rm;network rm;volume rm",
			contains: map[string]int{"info": 1, "rm": 2, "container exists": 2, "network exists": 1, "network rm": 1, "volume rm": 1, "volume exists": 1}},
		{name: "container still present is fatal", gens: 2, fail: "rm", exists: "0", wantErr: "rm failed",
			contains: map[string]int{"rm": 1, "container exists": 1, "network rm": 0, "volume rm": 0}},
		{name: "network still present is fatal", gens: 2, fail: "network rm", exists: "0", wantErr: "network failed",
			contains: map[string]int{"rm": 2, "container exists": 0, "network rm": 1, "network exists": 1, "volume rm": 0}},
		{name: "volume still present is fatal", delete: true, gens: 2, fail: "volume rm", exists: "0", wantErr: "volume failed",
			contains: map[string]int{"rm": 2, "container exists": 0, "network rm": 1, "network exists": 0, "volume rm": 1, "volume exists": 1}},
		// Nothing was prepared for the app, but the network (and the volume, when
		// deletion is enabled) are named after the app id, so they still go.
		{name: "unknown app", contains: map[string]int{"info": 1, "rm": 0, "network rm": 1, "volume rm": 0}},
		{name: "unknown app with volumes", delete: true, contains: map[string]int{"info": 1, "network rm": 1, "volume rm": 1}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakePodman(t)
			f.set("FAKE_PODMAN_FAIL", tc.fail)
			f.set("FAKE_PODMAN_EXISTS", tc.exists)
			d := f.driver(Config{DeleteVolumes: tc.delete})
			for gen := 1; gen <= tc.gens; gen++ {
				f.prepare(d, int64(gen))
			}
			f.reset()
			err := d.Cleanup(context.Background(), shimID)
			if tc.wantErr != "" {
				wantProblem(t, err, httpx.CodeUnavailable, tc.wantErr)
			} else if err != nil {
				t.Fatalf("cleanup: %v", err)
			}
			for name, want := range tc.contains {
				if got := f.counts()[name]; got != want {
					t.Errorf("%s calls = %d, want %d (calls %v)", name, got, want, f.calls())
				}
			}
			if f.counts()["network rm"] > 0 {
				if got := f.args("network rm", 0); !reflect.DeepEqual(got, []string{"network", "rm", "smush-" + shimID}) {
					t.Errorf("network rm argv = %q", got)
				}
			}
			if f.counts()["volume rm"] > 0 {
				if got := f.args("volume rm", 0); !reflect.DeepEqual(got, []string{"volume", "rm", "smush-data-" + shimID}) {
					t.Errorf("volume rm argv = %q", got)
				}
			}
			tracked, wantTracked := len(d.deployments), tc.gens
			if tc.wantErr == "" {
				wantTracked = 0 // a finished cleanup forgets the generations
			}
			if tracked != wantTracked {
				t.Errorf("driver still tracks %d deployments, want %d", tracked, wantTracked)
			}
		})
	}
}

// stubApp stands in for the container's HTTP listener so Start/Health/Invoke
// can be exercised end to end against the address podman reported.
type stubApp struct {
	mu     sync.Mutex
	reqs   []stubRequest
	status int
	body   string
	header http.Header
}

type stubRequest struct {
	method, path, host, body string
	header                   http.Header
}

func (s *stubApp) handler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		s.reqs = append(s.reqs, stubRequest{method: r.Method, path: r.URL.RequestURI(),
			host: r.Host, body: string(body), header: r.Header.Clone()})
		status, canned, hdr := s.status, s.body, s.header
		s.mu.Unlock()
		for k, vs := range hdr {
			for _, v := range vs {
				w.Header().Add(k, v)
			}
		}
		if status == 0 {
			status = http.StatusOK
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, canned)
	}
}

func (s *stubApp) requests() []stubRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]stubRequest(nil), s.reqs...)
}

// stubListener starts the stand-in container listener that the driver talks to
// over the endpoint podman reported.
func stubListener(t *testing.T, status int, body string, hdr http.Header) (*stubApp, *httptest.Server) {
	t.Helper()
	app := &stubApp{status: status, body: body, header: hdr}
	srv := httptest.NewServer(app.handler())
	t.Cleanup(srv.Close)
	return app, srv
}

// runningDriver returns a started driver whose published endpoint is the stub
// listener, so Health/Invoke travel over real HTTP to a recorded address.
func runningDriver(t *testing.T, f *fakePodman, lim backend.Limits, status int, body string, hdr http.Header) (*stubApp, *httptest.Server, *Driver) {
	t.Helper()
	app, srv := stubListener(t, status, body, hdr)
	f.set("FAKE_PODMAN_PORT", strings.TrimPrefix(srv.URL, "http://"))
	d := f.driver(Config{Limits: lim})
	f.prepare(d, shimGen)
	f.start(d, shimGen)
	return app, srv, d
}

func TestShimInvokeAndHealthUsePodmanEndpoint(t *testing.T) {
	f := newFakePodman(t)
	app, srv, d := runningDriver(t, f, backend.Limits{}, http.StatusOK, `{"ok":true}`, http.Header{"X-App": []string{"hi"}})
	f.reset()
	if err := d.Health(context.Background(), shimID, shimGen); err != nil {
		t.Fatalf("health: %v", err)
	}
	f.wantKeys("info") // the rootless availability check gates every request
	dialed := len(app.requests())
	if got := app.requests(); len(got) != 1 || got[0].method != http.MethodGet || got[0].path != "/health" {
		t.Errorf("health requests = %+v", got)
	}
	f.reset()
	res, err := d.Invoke(context.Background(), backend.Context{AppID: shimID, Generation: shimGen},
		backend.Request{Method: http.MethodPost, Path: "/echo?q=1", Body: json.RawMessage(`{"hello":"world"}`),
			Headers: map[string]string{"X-Test": "42", "Content-Type": "text/plain", "Host": "attacker.example"}})
	if err != nil {
		t.Fatalf("invoke: %v", err)
	}
	got := app.requests()
	if len(got) != dialed+1 {
		t.Fatalf("invoke reached the container app %d times", len(got)-dialed)
	}
	rq := got[len(got)-1]
	if rq.method != http.MethodPost || rq.path != "/echo?q=1" || rq.body != `{"hello":"world"}` {
		t.Errorf("request = %s %s body %q", rq.method, rq.path, rq.body)
	}
	if rq.header.Get("X-Test") != "42" {
		t.Errorf("caller header not forwarded: %v", rq.header)
	}
	if ct := rq.header.Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q, want the driver's JSON override", ct)
	}
	if want := strings.TrimPrefix(srv.URL, "http://"); rq.host != want {
		t.Errorf("Host = %q, want the podman-reported loopback address, not the caller's", rq.host)
	}
	if res.Status != http.StatusOK || string(res.Body) != `{"ok":true}` || res.Headers["X-App"] != "hi" {
		t.Errorf("response = %+v", res)
	}
	f.wantKeys("info") // invoking never mutates containers, networks or volumes
}

// Every rejection must happen before the driver dials the container endpoint, so
// that a rejected call never reaches the app. @srv in Path is replaced with the
// stub listener URL; dials is how many requests the container app may observe.
func TestShimInvokeRejections(t *testing.T) {
	bigBody := json.RawMessage(`{"k":"` + strings.Repeat("x", 64) + `"}`)
	cases := []struct {
		name     string
		env      map[string]string
		lim      backend.Limits
		id       string
		req      backend.Request
		prepared bool // registered but not started
		running  bool // started, so an endpoint exists
		health   bool // call Health instead of Invoke
		dead     bool // close the listener before calling
		status   int  // canned container response status (0 means 200)
		resp     string
		dials    int
		code     string
		msg      string
	}{
		{name: "podman unavailable", env: map[string]string{"FAKE_PODMAN_FAIL": "info"}, req: backend.Request{Method: "GET", Path: "/x"}, code: httpx.CodeUnavailable, msg: "info failed"},
		{name: "rootful podman", env: map[string]string{"FAKE_PODMAN_ROOTLESS": "0"}, req: backend.Request{Method: "GET", Path: "/x"}, code: httpx.CodeUnavailable, msg: "rootless"},
		{name: "invalid app id", id: "not-a-uuid", req: backend.Request{Method: "GET", Path: "/x"}, code: httpx.CodeInvalidArgument, msg: "invalid app UUID"},
		{name: "generation not running", prepared: true, req: backend.Request{Method: "GET", Path: "/x"}, code: httpx.CodeUnavailable, msg: "deployment not running"},
		{name: "path escapes root", running: true, req: backend.Request{Method: "GET", Path: "//evil"}, code: httpx.CodeInvalidArgument, msg: "invalid request path"},
		{name: "relative path", running: true, req: backend.Request{Method: "GET", Path: "evil"}, code: httpx.CodeInvalidArgument, msg: "invalid request path"},
		{name: "absolute path is not proxied", running: true, req: backend.Request{Method: "GET", Path: "@srv/evil"}, code: httpx.CodeInvalidArgument, msg: "invalid request path"},
		{name: "body must be json", running: true, req: backend.Request{Method: "POST", Path: "/x", Body: json.RawMessage(`nope`)}, code: httpx.CodeInvalidArgument, msg: "must be JSON"},
		// MemoryBytes must be set as well: New replaces the whole Limits value
		// with the defaults when it is unset.
		{name: "request too large", running: true, lim: backend.Limits{MemoryBytes: 1 << 20, MaxRequestBytes: 16}, req: backend.Request{Method: "POST", Path: "/x", Body: bigBody}, code: httpx.CodeQuota, msg: "request exceeds size limit"},
		{name: "invalid header", running: true, req: backend.Request{Method: "GET", Path: "/x", Headers: map[string]string{"X\nY": "1"}}, code: httpx.CodeInvalidArgument, msg: "invalid header"},
		{name: "response must be json", running: true, req: backend.Request{Method: "GET", Path: "/x"}, resp: "plain text", dials: 1, code: httpx.CodeUnavailable, msg: "must be JSON"},
		{name: "response too large", running: true, lim: backend.Limits{MemoryBytes: 1 << 20, MaxResponseBytes: 16}, req: backend.Request{Method: "GET", Path: "/x"}, resp: `{"` + strings.Repeat("y", 64) + `":true}`, dials: 1, code: httpx.CodeQuota, msg: "response exceeds size limit"},
		{name: "health non-200", running: true, health: true, status: http.StatusServiceUnavailable, resp: `{}`, dials: 1, code: httpx.CodeUnavailable, msg: "503"},
		{name: "health endpoint is dead", running: true, health: true, dead: true, code: httpx.CodeUnavailable, msg: "OCI health check failed"},
		{name: "invalid method", running: true, req: backend.Request{Method: "GET /x", Path: "/x"}, code: httpx.CodeInvalidArgument, msg: "invalid request"},
		{name: "endpoint is dead", running: true, dead: true, req: backend.Request{Method: "GET", Path: "/x"}, code: httpx.CodeUnavailable, msg: "OCI request failed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakePodman(t)
			status, resp := tc.status, tc.resp
			if status == 0 {
				status = http.StatusOK
			}
			if resp == "" {
				resp = `{"ok":true}`
			}
			app, srv := stubListener(t, status, resp, nil)
			f.set("FAKE_PODMAN_PORT", strings.TrimPrefix(srv.URL, "http://"))
			d := f.driver(Config{Limits: tc.lim})
			if tc.prepared || tc.running {
				f.prepare(d, shimGen)
			}
			if tc.running {
				f.start(d, shimGen)
			}
			for k, v := range tc.env {
				f.set(k, v)
			}
			if tc.dead {
				srv.Close() // podman still advertises the endpoint, nothing listens
			}
			req, id := tc.req, tc.id
			if id == "" {
				id = shimID
			}
			req.Path = strings.Replace(req.Path, "@srv", srv.URL, 1)
			f.reset()
			ctx := context.Background()
			var err error
			if tc.health {
				err = d.Health(ctx, id, shimGen)
			} else {
				_, err = d.Invoke(ctx, backend.Context{AppID: id, Generation: shimGen}, req)
			}
			wantProblem(t, err, tc.code, tc.msg)
			if n := len(app.requests()); n != tc.dials {
				t.Errorf("%d requests reached the container app, want %d: %+v", n, tc.dials, app.requests())
			}
			if n := len(f.calls()); n > 1 {
				t.Errorf("rejected call ran %d podman commands, want at most the availability check: %v", n, f.calls())
			}
		})
	}
}
