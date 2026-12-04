// testserver runs an isolated real API for native replay integration tests.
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
	"flag"
	"fmt"
	"io"
	"log"
	"math/big"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/dbirks/smush/internal/api"
	"github.com/dbirks/smush/internal/config"
	"github.com/dbirks/smush/internal/pairing"
)

type descriptor struct {
	BaseURL         string `json:"baseURL"`
	PairingCode     string `json:"pairingCode"`
	AppID           string `json:"appId"`
	AppUUID         string `json:"appUuid"`
	AdminToken      string `json:"adminToken"`
	Certificate     string `json:"certificate"`
	ProviderAlias   string `json:"providerAlias"`
	ConnectionAlias string `json:"connectionAlias"`
}

// upstreamCounters tallies hits on the loopback mock upstream so replay tests can assert
// server-side effects (one hit per logical operation, not one per delivery attempt).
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

// testCert builds a self-signed server certificate for the loopback API listener. The same
// certificate is reused when the server restarts so the SPKI pinned by native replay tests
// stays valid across a restart (POST /__testserver/restart).
func testCert() (tls.Certificate, *x509.Certificate, *x509.CertPool, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, nil, nil, err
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
		return tls.Certificate{}, nil, nil, err
	}
	leaf, err := x509.ParseCertificate(d)
	if err != nil {
		return tls.Certificate{}, nil, nil, err
	}
	pool := x509.NewCertPool()
	pool.AddCert(leaf)
	return tls.Certificate{Certificate: [][]byte{d}, PrivateKey: key}, leaf, pool, nil
}

type fixture struct {
	server   atomic.Pointer[api.Server]
	http     *http.Server
	addr     string
	tlsCfg   *tls.Config
	client   *http.Client
	upstream *httptest.Server
	counters *upstreamCounters
	dir      string
	desc     descriptor
}

func (f *fixture) close() {
	if f.http != nil {
		f.http.Close()
	}
	if f.upstream != nil {
		f.upstream.Close()
	}
	if srv := f.server.Swap(nil); srv != nil {
		_ = srv.Close()
	}
	_ = os.RemoveAll(f.dir)
}

// serve is the stable mux on the API listener: the /__testserver/* hooks are test-only, the
// rest of the traffic is delegated to the current api.Server.
func (f *fixture) serve(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet && r.URL.Path == "/__testserver/counters" {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(f.counters.snapshot())
		return
	}
	if r.Method == http.MethodPost && r.URL.Path == "/__testserver/restart" {
		if err := f.restart(); err != nil {
			http.Error(w, "restart: "+err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"ok":true}`)
		return
	}
	srv := f.server.Load()
	if srv == nil {
		http.Error(w, "server restarting", http.StatusServiceUnavailable)
		return
	}
	srv.Handler().ServeHTTP(w, r)
}

// restart stops the API server (closing the database and the single-writer lock), reopens it
// from the same on-disk paths, and serves on the same address with the same certificate, so
// native replay tests can exercise a lost response followed by a replay after a restart.
func (f *fixture) restart() error {
	if err := f.http.Close(); err != nil {
		return err
	}
	if srv := f.server.Swap(nil); srv != nil {
		if err := srv.Close(); err != nil {
			return err
		}
	}
	paths, err := config.ResolvePaths(f.dir)
	if err != nil {
		return err
	}
	ns, err := api.New(context.Background(), api.Options{Paths: paths, Server: config.DefaultServer()})
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", f.addr)
	if err != nil {
		_ = ns.Close()
		return err
	}
	f.http = &http.Server{Handler: http.HandlerFunc(f.serve)}
	f.server.Store(ns)
	go f.http.Serve(tls.NewListener(ln, f.tlsCfg))
	// The api.Server (and its backend driver) is new after a restart; warm it
	// before answering so the first backend request of the next test case is not
	// the one that pays an engine compile.
	return warmBackendLogged("after restart")
}

func start() (_ *fixture, err error) {
	// Warm the backend engine before anything else: the descriptor file is the
	// gate the native tests wait on, so nothing may be published ahead of a hot
	// engine (see warm.go).
	if err := warmBackendLogged("startup"); err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp("", "smush-testserver-")
	if err != nil {
		return nil, err
	}
	f := &fixture{dir: dir}
	defer func() {
		if err != nil {
			f.close()
		}
	}()
	paths, err := config.ResolvePaths(dir)
	if err != nil {
		return nil, err
	}
	srv, err := api.New(context.Background(), api.Options{Paths: paths, Server: config.DefaultServer()})
	if err != nil {
		return nil, err
	}
	f.server.Store(srv)
	bootstrap, _, err := srv.Bootstrap(context.Background())
	if err != nil {
		return nil, err
	}
	// Local mock upstream (loopback, no external egress) standing in for the connection target,
	// with a hit counter exposed at /__testserver/counters on the API TLS listener so native
	// replay tests can verify server-side effect counts. The AI alias uses the server's built-in
	// fake driver (internal/providers), which needs no network at all.
	f.counters = newUpstreamCounters()
	cert, leaf, pool, err := testCert()
	if err != nil {
		return nil, err
	}
	f.tlsCfg = &tls.Config{Certificates: []tls.Certificate{cert}}
	f.client = &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}}
	f.upstream = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.counters.record(r)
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
	f.addr = ln.Addr().String()
	f.http = &http.Server{Handler: http.HandlerFunc(f.serve)}
	f.desc.BaseURL = "https://" + f.addr
	f.desc.Certificate = string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Certificate[0]}))
	go f.http.Serve(tls.NewListener(ln, f.tlsCfg))
	f.desc.PairingCode, err = pairing.QRPayload(f.desc.BaseURL, leaf)
	if err != nil {
		return nil, err
	}
	f.desc.AppID = "com.example.replay"
	f.desc.ProviderAlias = "mock-llm"
	f.desc.ConnectionAlias = "echo-svc"
	var redeemed struct {
		Token string `json:"token"`
	}
	if err = f.call("POST", "/auth/bootstrap", map[string]any{"token": bootstrap, "label": "replay test"}, "", &redeemed); err != nil {
		return nil, err
	}
	f.desc.AdminToken = redeemed.Token
	var app struct {
		ID string `json:"id"`
	}
	if err = f.call("POST", "/apps", map[string]any{"appId": f.desc.AppID, "name": "Replay test"}, redeemed.Token, &app); err != nil {
		return nil, err
	}
	f.desc.AppUUID = app.ID
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	draft, _ := json.Marshal(map[string]any{"appId": f.desc.AppID, "runtimeRange": ">=1.0.0", "sdkVersion": "1.0.0", "targets": []string{"android", "ios"}, "entryKind": "script", "storageSchemaVersion": 1, "requestedCapabilities": []string{"backend", "connections.request", "ai.chat", "jobs.submit"}, "backend": map[string]any{"kind": "wasm-js", "jobs": []any{map[string]any{"type": "research", "safeToRetry": true}}}})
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
	req, err := http.NewRequest("POST", f.desc.BaseURL+"/api/v1/apps/"+app.ID+"/generations", &b)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+redeemed.Token)
	req.Header.Set("Content-Type", w.FormDataContentType())
	resp, err := f.client.Do(req)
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
	if err = f.call("POST", "/admin/providers", map[string]any{"alias": f.desc.ProviderAlias, "kind": "llm", "driver": "fake", "model": "test"}, redeemed.Token, nil); err != nil {
		return nil, err
	}
	if err = f.call("POST", "/admin/connections", map[string]any{"alias": f.desc.ConnectionAlias, "origin": f.upstream.URL, "pathPrefixes": []string{"/api"}, "methods": []string{"POST"}, "allowPrivate": true, "allowedCidrs": []string{"127.0.0.0/8"}, "maxBytes": 4096, "timeoutMs": 5000, "appIds": []string{app.ID}}, redeemed.Token, nil); err != nil {
		return nil, err
	}
	for _, cap := range []string{"backend", "connections", "ai.chat", "jobs.submit"} {
		if err = f.call("POST", "/admin/grants", map[string]any{"appId": app.ID, "capability": cap, "decision": "allow", "confirm": true}, redeemed.Token, nil); err != nil {
			return nil, err
		}
	}
	return f, nil
}
func (f *fixture) call(method, path string, body any, token string, out any) error {
	data, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequest(method, f.desc.BaseURL+"/api/v1"+path, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := f.client.Do(req)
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
	if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	if err = os.WriteFile(tmp, data, 0600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
func main() {
	out := flag.String("out", "", "descriptor path")
	flag.Parse()
	if *out == "" {
		log.Fatal("-out is required")
	}
	f, err := start()
	if err != nil {
		log.Fatal(err)
	}
	defer f.close()
	if err = writeDescriptor(*out, f.desc); err != nil {
		log.Fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	<-ctx.Done()
}
