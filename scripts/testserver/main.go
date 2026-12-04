// testserver is the supervisor for the native replay integration tests. It runs the real
// API in a CHILD OS process (re-executing its own binary) and serves the test-only hooks
// on a stable TLS listener. POST /__testserver/restart really kills the child (SIGTERM,
// SIGKILL after a grace period), waits for its exit, and starts a new child on the same
// data directory, the same external address and the same TLS certificate — so native
// replay tests exercise recovery from an actual process restart in which every
// process-global state is gone (RR16-001), while SPKI pinning survives.
//
// The loopback mock upstream and its hit counters live in the supervisor, so
// /__testserver/counters persists across restarts (the native tests take deltas against
// it). The supervisor never opens the API database itself: the child holds the
// single-writer instance lock for its whole life.
package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"math/big"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/dbirks/smush/internal/pairing"
)

// childEntryTest is the test that acts as the child-process entry point when the supervisor
// is itself a `go test` binary (see childLaunch). Keep the name in sync with main_test.go.
const childEntryTest = "TestSmushTestserverChildEntry"

const (
	// childReadyTimeout bounds how long the supervisor waits for a child to warm the wasm
	// engine (up to warmBudget in warm.go) and report ready.
	childReadyTimeout = 5 * time.Minute
	// childStopGrace is how long a child gets to drain and release its DB and the
	// single-writer lock before the supervisor SIGKILLs it.
	childStopGrace = 10 * time.Second
)

// descriptor is the JSON the native tests read. The existing fields are stable; new fields
// are additive.
type descriptor struct {
	BaseURL         string `json:"baseURL"`
	PairingCode     string `json:"pairingCode"`
	AppID           string `json:"appId"`
	AppUUID         string `json:"appUuid"`
	AdminToken      string `json:"adminToken"`
	Certificate     string `json:"certificate"`
	ProviderAlias   string `json:"providerAlias"`
	ConnectionAlias string `json:"connectionAlias"`
	// ChildPID identifies the API child process currently serving.
	ChildPID int `json:"childPid"`
}

// upstreamCounters tallies hits on the loopback mock upstream so replay tests can assert
// server-side effects (one hit per logical operation, not one per delivery attempt). It
// lives in the supervisor on purpose: restarts must not reset it, because the native tests
// take deltas across restarts.
type upstreamCounters struct {
	mu    sync.Mutex
	total int
	paths map[string]int
}

func newUpstreamCounters() *upstreamCounters {
	return &upstreamCounters{paths: map[string]int{}}
}

func (c *upstreamCounters) record(r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.total++
	c.paths[r.Method+" "+r.URL.Path]++
}

func (c *upstreamCounters) snapshot() map[string]any {
	c.mu.Lock()
	defer c.mu.Unlock()
	paths := map[string]int{}
	for k, v := range c.paths {
		paths[k] = v
	}
	return map[string]any{"total": c.total, "paths": paths}
}

// testCert builds a self-signed server certificate for the loopback API listener.
func testCert() (tls.Certificate, *x509.Certificate, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: "smush-testserver"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1"), net.ParseIP("::1")},
	}
	d, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	leaf, err := x509.ParseCertificate(d)
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	return tls.Certificate{Certificate: [][]byte{d}, PrivateKey: key}, leaf, nil
}

// loadOrCreateCert persists the test certificate and key as PEM files in the fixture dir
// and reuses them if they are already there, so the supervisor always serves the same
// key/cert pair — hence the same SPKI pin — and a fixture dir that outlives the supervisor
// keeps its TLS identity.
func loadOrCreateCert(certFile, keyFile string) (tls.Certificate, *x509.Certificate, error) {
	if certPEM, err := os.ReadFile(certFile); err == nil {
		if keyPEM, err := os.ReadFile(keyFile); err == nil {
			cert, err := tls.X509KeyPair(certPEM, keyPEM)
			if err == nil {
				leaf, err := x509.ParseCertificate(cert.Certificate[0])
				if err == nil {
					return cert, leaf, nil
				}
			}
		}
	}
	cert, leaf, err := testCert()
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	keyDER, err := x509.MarshalECPrivateKey(cert.PrivateKey.(*ecdsa.PrivateKey))
	if err != nil {
		return tls.Certificate{}, nil, err
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0600); err != nil {
		return tls.Certificate{}, nil, err
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Certificate[0]})
	if err := os.WriteFile(certFile, certPEM, 0600); err != nil {
		return tls.Certificate{}, nil, err
	}
	return cert, leaf, nil
}

// pidAlive reports whether a process with the given PID currently exists.
func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	if runtime.GOOS == "windows" {
		return true // no signal(0) on Windows; assume alive
	}
	return p.Signal(syscall.Signal(0)) == nil
}

// apiChild is the supervisor's handle on one API child process.
type apiChild struct {
	cmd      *exec.Cmd
	pid      int
	proxy    *httputil.ReverseProxy
	ready    childReady
	exited   chan struct{}
	exitErr  error
	stopOnce sync.Once
}

// stop sends SIGTERM and waits up to childStopGrace for the exit, escalating to SIGKILL.
// It is idempotent; the caller holds the supervisor lock.
func (c *apiChild) stop() {
	c.stopOnce.Do(func() {
		if pidAlive(c.pid) {
			_ = c.cmd.Process.Signal(syscall.SIGTERM)
		}
		select {
		case <-c.exited:
		case <-time.After(childStopGrace):
			_ = c.cmd.Process.Kill()
			<-c.exited
		}
	})
}

// supervisor owns the fixture dir, the stable TLS listener with the test hooks, and the
// mock upstream; the current apiChild serves all API traffic.
type supervisor struct {
	mu        sync.Mutex
	child     *apiChild
	addr      string
	httpSrv   *http.Server
	tlsCfg    *tls.Config
	rootCAs   *x509.CertPool
	certFile  string
	keyFile   string
	client    *http.Client
	upstream  *httptest.Server
	counters  *upstreamCounters
	dir       string
	readyFile string
	desc      descriptor
	// ctx is cancelled when the supervisor receives SIGTERM/SIGINT (or on the
	// supervisor entry's context cancellation); every startup phase waits on it so
	// termination during warm-up or fixture setup kills and reaps the child and
	// removes the fixture dir (RR17-001).
	ctx context.Context
	// statusFile is optional: when the env var SMUSH_TESTSERVER_STATUS is set, the
	// supervisor atomically writes {"pid":<child pid>,"dir":<fixture dir>} here right
	// after each child launches, so a test can observe the child PID before the
	// descriptor exists. It is removed on close.
	statusFile string
}

func (s *supervisor) currentChild() *apiChild {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.child
}

// childPID reports the PID of the API child currently serving (0 while none is up).
func (s *supervisor) childPID() int {
	if c := s.currentChild(); c != nil {
		return c.pid
	}
	return 0
}

// serve is the stable mux on the TLS listener: the /__testserver/* hooks are test-only and
// answered by the supervisor, the rest of the traffic is reverse-proxied to the current
// API child.
func (s *supervisor) serve(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet && r.URL.Path == "/__testserver/counters" {
		snap := s.counters.snapshot()
		snap["childPid"] = s.childPID()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(snap)
		return
	}
	if r.Method == http.MethodPost && r.URL.Path == "/__testserver/restart" {
		oldPid, newPid, err := s.restart()
		if err != nil {
			http.Error(w, "restart: "+err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "oldPid": oldPid, "newPid": newPid})
		return
	}
	c := s.currentChild()
	if c == nil {
		http.Error(w, "server restarting", http.StatusServiceUnavailable)
		return
	}
	c.proxy.ServeHTTP(w, r)
}

// restart replaces the API child with a fresh OS process on the same data dir, the same
// external address and the same certificate: SIGTERM the old child (SIGKILL after the
// grace period), wait for its exit (releasing the DB and the single-writer lock), start a
// new child and wait until it reports ready (engine warmed, DB reopened, listener bound).
// It returns the old and new child PIDs.
func (s *supervisor) restart() (int, int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	old := s.child
	if old == nil {
		return 0, 0, errors.New("no API child running")
	}
	oldPid := old.pid
	old.stop()
	if old.exitErr != nil {
		log.Printf("testserver: child %d exited with error during shutdown: %v", oldPid, old.exitErr)
	}
	c, _, err := s.startChild()
	if err != nil {
		s.child = nil
		return oldPid, 0, err
	}
	log.Printf("testserver: restart: child process %d -> %d", oldPid, c.pid)
	return oldPid, c.pid, nil
}

// childLaunch returns the args and env for re-executing this binary as the API child.
//
// In a production build the binary's entry point is main(), which handles the -child flag.
// Under `go test` the binary's entry point is the generated testing main, which never
// calls main(); instead the test binary selects the single child-entry test by name and
// the fixture state travels in the environment.
func childLaunch(dir, readyFile, certFile, keyFile string) ([]string, []string) {
	env := os.Environ()
	// RR18-001: the child verifies this PID (its parent at launch) before and during
	// startup (child.go); if the supervisor dies, the child exits instead of being
	// reparented and serving against the replacement parent.
	env = append(env, "SMUSH_TESTSERVER_PARENT_PID="+strconv.Itoa(os.Getpid()))
	if flag.Lookup("test.run") != nil {
		return []string{"-test.run=^" + childEntryTest + "$", "-test.timeout=1h"},
			append(env,
				"SMUSH_TESTSERVER_CHILD_DIR="+dir,
				"SMUSH_TESTSERVER_CHILD_READY="+readyFile,
				"SMUSH_TESTSERVER_CHILD_CERT="+certFile,
				"SMUSH_TESTSERVER_CHILD_KEY="+keyFile)
	}
	return []string{"-child", "-dir", dir, "-readyFile", readyFile, "-certFile", certFile, "-keyFile", keyFile}, env
}

// startChild launches the API child process and waits until it reports ready (engine
// warmed, DB open, listener bound; verified against the launched PID). The caller holds
// s.mu. It also returns the one-time bootstrap token when the child created a fresh DB.
func (s *supervisor) startChild() (*apiChild, string, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, "", err
	}
	_ = os.Remove(s.readyFile)
	args, env := childLaunch(s.dir, s.readyFile, s.certFile, s.keyFile)
	cmd := exec.Command(exe, args...)
	cmd.Env = env
	cmd.Stdout = os.Stderr
	cmd.Stderr = os.Stderr
	cmd.SysProcAttr = childProcAttr()
	c := &apiChild{cmd: cmd, exited: make(chan struct{})}
	type startedResult struct {
		pid int
		err error
	}
	started := make(chan startedResult, 1)
	go func() {
		// Pdeathsig is armed against the OS thread that forks, and the Go runtime
		// reuses that thread: a later goroutine that locks it and exits while locked
		// makes the runtime kill the thread, and the kernel SIGKILLs the child
		// although the supervisor is still alive (go.dev/issue/27505, go.dev/issue/20395;
		// docs/research/pdeathsig-go.md). So one goroutine owns this child's OS thread
		// from Start until the child is reaped: it starts AND waits for it, and the
		// deferred UnlockOSThread runs only after Wait, so the thread goes back to the
		// pool alive. One locked thread per live child; restart() reaps before starting.
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		if err := cmd.Start(); err != nil {
			started <- startedResult{err: err}
			return
		}
		started <- startedResult{pid: cmd.Process.Pid}
		c.exitErr = cmd.Wait()
		close(c.exited)
	}()
	res := <-started
	if res.err != nil {
		return nil, "", fmt.Errorf("start child: %w", res.err)
	}
	c.pid = res.pid
	if s.statusFile != "" {
		status, _ := json.Marshal(map[string]any{"pid": c.pid, "dir": s.dir})
		_ = os.WriteFile(s.statusFile+".tmp", status, 0600)
		_ = os.Rename(s.statusFile+".tmp", s.statusFile)
	}
	deadline := time.Now().Add(childReadyTimeout)
	for {
		select {
		case <-s.ctx.Done():
			// Terminated during warm-up: kill and reap the child before returning;
			// the caller's deferred close() removes the fixture dir (RR17-001).
			c.stop()
			return nil, "", s.ctx.Err()
		case <-c.exited:
			return nil, "", fmt.Errorf("child %d exited before ready: %v", c.pid, c.exitErr)
		case <-time.After(100 * time.Millisecond):
		}
		ready, err := readChildReady(s.readyFile)
		if err == nil && ready.PID == c.pid {
			// The child terminates TLS with the same certificate, and this proxy rewrites
			// only r.URL (the client's Host header passes through untouched), so the API
			// sees https://<supervisor-host>/... — the exact URI the native clients sign
			// into their DPoP proofs.
			target, err := url.Parse("https://" + ready.Addr)
			if err != nil {
				c.stop()
				return nil, "", fmt.Errorf("child %d bad ready addr %q: %w", c.pid, ready.Addr, err)
			}
			c.proxy = &httputil.ReverseProxy{
				Director:  func(r *http.Request) { r.URL.Scheme, r.URL.Host = target.Scheme, target.Host },
				Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: s.rootCAs}},
			}
			c.ready = ready
			_ = os.Remove(s.readyFile) // consumed once; the child also unlinks it on exit
			s.child = c
			log.Printf("testserver: child %d ready at https://%s (warm: %+v)", c.pid, ready.Addr, ready.Warm)
			return c, ready.BootstrapToken, nil
		}
		if time.Now().After(deadline) {
			c.stop()
			return nil, "", fmt.Errorf("child %d not ready within %s", c.pid, childReadyTimeout)
		}
	}
}

func (s *supervisor) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.httpSrv != nil {
		_ = s.httpSrv.Close()
	}
	if c := s.child; c != nil {
		c.stop()
		s.child = nil
	}
	if s.upstream != nil {
		s.upstream.Close()
	}
	_ = os.RemoveAll(s.dir)
	if s.statusFile != "" {
		_ = os.Remove(s.statusFile)
	}
}

func start(ctx context.Context) (_ *supervisor, err error) {
	dir, err := os.MkdirTemp("", "smush-testserver-")
	if err != nil {
		return nil, err
	}
	s := &supervisor{dir: dir, readyFile: filepath.Join(dir, "testserver-child.ready.json"), ctx: ctx,
		statusFile: os.Getenv("SMUSH_TESTSERVER_STATUS")}
	defer func() {
		if err != nil {
			s.close()
		}
	}()
	cert, leaf, err := loadOrCreateCert(filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key"))
	if err != nil {
		return nil, err
	}
	s.certFile = filepath.Join(dir, "tls.crt")
	s.keyFile = filepath.Join(dir, "tls.key")
	pool := x509.NewCertPool()
	pool.AddCert(leaf)
	s.rootCAs = pool
	s.tlsCfg = &tls.Config{Certificates: []tls.Certificate{cert}}
	s.client = &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}}
	// Local mock upstream (loopback, no external egress) standing in for the connection
	// target, with a hit counter exposed at /__testserver/counters on the TLS listener so
	// native replay tests can verify server-side effect counts. The AI alias uses the
	// server's built-in fake driver (internal/providers), which needs no network at all.
	// It lives in the supervisor so the counters survive child restarts.
	s.counters = newUpstreamCounters()
	s.upstream = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.counters.record(r)
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "chat/completions") {
			io.WriteString(w, `{"model":"test","choices":[{"message":{"content":"ok"},"finish_reason":"stop"}]}`)
		} else {
			io.WriteString(w, `{"ok":true}`)
		}
	}))
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	s.addr = ln.Addr().String()
	s.httpSrv = &http.Server{Handler: http.HandlerFunc(s.serve)}
	go s.httpSrv.Serve(tls.NewListener(ln, s.tlsCfg))
	s.desc.BaseURL = "https://" + s.addr
	s.desc.Certificate = string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Certificate[0]}))
	if s.desc.PairingCode, err = pairing.QRPayload(s.desc.BaseURL, leaf); err != nil {
		return nil, err
	}
	s.desc.AppID = "com.example.replay"
	s.desc.ProviderAlias = "mock-llm"
	s.desc.ConnectionAlias = "echo-svc"

	// The first child owns the API for the whole fixture; the setup below goes over the
	// proxy exactly like native client traffic does. The fresh DB makes the child the
	// owner of the one-time bootstrap token, which it hands over in its ready file.
	child, bootstrapToken, err := s.startChild()
	if err != nil {
		return nil, err
	}
	s.desc.ChildPID = child.pid
	var redeemed struct {
		Token string `json:"token"`
	}
	if err = s.call("POST", "/auth/bootstrap", map[string]any{"token": bootstrapToken, "label": "replay test"}, "", &redeemed); err != nil {
		return nil, err
	}
	s.desc.AdminToken = redeemed.Token
	var app struct {
		ID string `json:"id"`
	}
	if err = s.call("POST", "/apps", map[string]any{"appId": s.desc.AppID, "name": "Replay test"}, redeemed.Token, &app); err != nil {
		return nil, err
	}
	s.desc.AppUUID = app.ID
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	draft, _ := json.Marshal(map[string]any{"appId": s.desc.AppID, "runtimeRange": ">=1.0.0", "sdkVersion": "1.0.0", "targets": []string{"android", "ios"}, "entryKind": "script", "storageSchemaVersion": 1, "requestedCapabilities": []string{"backend", "connections.request", "ai.chat", "jobs.submit"}, "backend": map[string]any{"kind": "wasm-js", "jobs": []any{map[string]any{"type": "research", "safeToRetry": true}}}})
	if err = w.WriteField("manifestDraft", string(draft)); err != nil {
		return nil, err
	}
	// The handle route counts invocations in the app DB so replay tests can prove a lost-response
	// retry did not re-run the backend (mirrors internal/api/outbox_replay_contract_test.go).
	backend := `globalThis.__smushBackend = {jobs:{research: async (input) => input}, handle: async (req, ctx) => { const n = ((await ctx.db.get("replayCount")) || 0) + 1; await ctx.db.set("replayCount", n); return { status: 200, body: { count: n } }; }};`
	for name, data := range map[string]string{"bundle": "export default function main(){return null}", "backend": backend} {
		var p io.Writer
		p, err = w.CreateFormFile(name, name+".js")
		if err != nil {
			return nil, err
		}
		if _, err = io.WriteString(p, data); err != nil {
			return nil, err
		}
	}
	if err = w.Close(); err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(s.ctx, "POST", s.desc.BaseURL+"/api/v1/apps/"+app.ID+"/generations", &b)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+redeemed.Token)
	req.Header.Set("Content-Type", w.FormDataContentType())
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, err
	}
	raw, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != 201 {
		return nil, fmt.Errorf("generation: %d %s", resp.StatusCode, raw)
	}
	if err = s.call("POST", "/admin/providers", map[string]any{"alias": s.desc.ProviderAlias, "kind": "llm", "driver": "fake", "model": "test"}, redeemed.Token, nil); err != nil {
		return nil, err
	}
	if err = s.call("POST", "/admin/connections", map[string]any{"alias": s.desc.ConnectionAlias, "origin": s.upstream.URL, "pathPrefixes": []string{"/api"}, "methods": []string{"POST"}, "allowPrivate": true, "allowedCidrs": []string{"127.0.0.0/8"}, "maxBytes": 4096, "timeoutMs": 5000, "appIds": []string{app.ID}}, redeemed.Token, nil); err != nil {
		return nil, err
	}
	for _, cap := range []string{"backend", "connections", "ai.chat", "jobs.submit"} {
		if err = s.call("POST", "/admin/grants", map[string]any{"appId": app.ID, "capability": cap, "decision": "allow", "confirm": true}, redeemed.Token, nil); err != nil {
			return nil, err
		}
	}
	return s, nil
}

func (s *supervisor) call(method, path string, body any, token string, out any) error {
	data, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(s.ctx, method, s.desc.BaseURL+"/api/v1"+path, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("%s %s: %d %s", method, path, resp.StatusCode, raw)
	}
	if out != nil {
		return json.Unmarshal(raw, out)
	}
	return nil
}

func writeDescriptor(path string, d descriptor) error {
	data, err := json.Marshal(d)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	if err := os.WriteFile(tmp, data, 0600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func main() {
	child := flag.Bool("child", false, "hidden: run as the supervised API child process")
	cdir := flag.String("dir", "", "hidden (with -child): instance home dir")
	ready := flag.String("readyFile", "", "hidden (with -child): where to write the ready file")
	certFile := flag.String("certFile", "", "hidden (with -child): TLS certificate PEM")
	keyFile := flag.String("keyFile", "", "hidden (with -child): TLS private key PEM")
	out := flag.String("out", "", "descriptor path")
	flag.Parse()
	if *child {
		if *cdir == "" || *ready == "" || *certFile == "" || *keyFile == "" {
			log.Fatal("-child requires -dir, -readyFile, -certFile and -keyFile")
		}
		runChild(*cdir, *ready, *certFile, *keyFile)
		return
	}
	if *out == "" {
		log.Fatal("-out is required")
	}
	// Termination handling is installed BEFORE the child is spawned: a SIGTERM during
	// warm-up or fixture setup (e.g. a CI deadline firing) cancels ctx, start() kills
	// and reaps the child, and the deferred close removes the fixture dir (RR17-001).
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	s, err := start(ctx)
	if err != nil {
		// start() already ran its cleanup (child killed and reaped, fixture dir removed).
		log.Printf("testserver: startup failed: %v", err)
		os.Exit(1)
	}
	defer s.close()
	if err := writeDescriptor(*out, s.desc); err != nil {
		// Error return path: run the deferred cleanup (close) instead of log.Fatal,
		// which would skip it and orphan the child (RR17-001).
		log.Printf("testserver: write descriptor: %v", err)
		s.close()
		os.Exit(1)
	}
	<-ctx.Done()
}
