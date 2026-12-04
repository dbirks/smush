package api

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/providers"
	"github.com/go-jose/go-jose/v4"
)

func uploadReplayGeneration(t *testing.T, client *http.Client, base, token, app, appKey, kind string, bundle []byte) {
	t.Helper()
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	draft, _ := json.Marshal(map[string]any{"appId": appKey, "runtimeRange": ">=1.0.0", "sdkVersion": "1.0.0", "targets": []string{"watchos"}, "entryKind": "script", "storageSchemaVersion": 1, "requestedCapabilities": []string{"backend", "connections.request", "ai.chat", "jobs.submit"}, "backend": map[string]any{"kind": "wasm-js", "jobs": []any{map[string]any{"type": kind, "safeToRetry": true}}}})
	if err := w.WriteField("manifestDraft", string(draft)); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{"bundle": []byte(`export default function main(){return null}`), "backend": bundle} {
		p, err := w.CreateFormFile(name, name+".js")
		if err != nil {
			t.Fatal(err)
		}
		if _, err = p.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest("POST", base+"/api/v1/apps/"+app+"/generations", &b)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", w.FormDataContentType())
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 201 {
		t.Fatalf("upload: %d %s", resp.StatusCode, raw)
	}
}

func TestOutboxReplayContract(t *testing.T) {
	ctx := context.Background()
	s, base, _, stop := startTestServer(t, testPaths(t), nil)
	defer stop()
	token := nrsBootstrapAdminToken(t, ctx, s, "jobs-runtime")
	client := &http.Client{Timeout: 10 * time.Second}
	do := newNrsDoHTTP(t, client)
	call := func(method, path string, body any, headers map[string]string, want int) []byte {
		t.Helper()
		_, b := do(nrsJSONRequest(method, path, body, headers, base, want))
		return b
	}
	admin := map[string]string{"Authorization": "Bearer " + token}
	var app struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(call("POST", "/apps", map[string]any{"appId": "com.example.jobruntime", "name": "Job runtime"}, admin, 201), &app); err != nil {
		t.Fatal(err)
	}
	bundle := []byte(`globalThis.__smushBackend = {jobs:{research: async (input, ctx) => { await ctx.db.set("research", input); return {saved:input}; }}, handle: async (req,ctx) => { let n = (await ctx.db.get("count")) || 0; await ctx.db.set("count", n + 1); return {status:200,body:{count:n + 1}}; }};`)
	uploadReplayGeneration(t, client, base, token, app.ID, "com.example.jobruntime", "research", bundle)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	seq := 0
	proof := func(method, path, tok string) string {
		t.Helper()
		seq++
		signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: key}, (&jose.SignerOptions{}).WithType("dpop+jwt").WithHeader("jwk", jose.JSONWebKey{Key: &key.PublicKey}))
		if err != nil {
			t.Fatal(err)
		}
		path, _, _ = strings.Cut(path, "?")
		claims := map[string]any{"jti": fmt.Sprintf("runtime-%d", seq), "htm": method, "htu": base + "/api/v1" + path, "iat": time.Now().Unix()}
		if tok != "" {
			h := sha256.Sum256([]byte(tok))
			claims["ath"] = base64.RawURLEncoding.EncodeToString(h[:])
		}
		raw, _ := json.Marshal(claims)
		sig, err := signer.Sign(raw)
		if err != nil {
			t.Fatal(err)
		}
		out, err := sig.CompactSerialize()
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	var enroll struct {
		DeviceCode string `json:"deviceCode"`
		UserPhrase string `json:"userPhrase"`
	}
	if err := json.Unmarshal(call("POST", "/enrollments", map[string]any{"publicJwk": jose.JSONWebKey{Key: &key.PublicKey}, "label": "runtime", "platform": "watchos", "runtimeVersion": "1.0.0", "nonce": "runtime-nonce"}, nil, 201), &enroll); err != nil {
		t.Fatal(err)
	}
	call("POST", "/admin/enrollments/approve-phrase", map[string]any{"phrase": enroll.UserPhrase}, admin, 200)
	var dev struct {
		ID    string `json:"deviceId"`
		Token string `json:"accessToken"`
	}
	if err := json.Unmarshal(call("POST", "/enrollments/poll", map[string]any{"deviceCode": enroll.DeviceCode}, map[string]string{"DPoP": proof("POST", "/enrollments/poll", "")}, 200), &dev); err != nil {
		t.Fatal(err)
	}
	var dep struct {
		Sequence int64 `json:"sequence"`
	}
	if err := json.Unmarshal(call("POST", "/apps/"+app.ID+"/deployments", map[string]any{"deviceId": dev.ID, "generation": 1}, admin, 201), &dep); err != nil {
		t.Fatal(err)
	}
	device := func(method, path string, body any, want int) []byte {
		return call(method, path, body, map[string]string{"Authorization": "DPoP " + dev.Token, "DPoP": proof(method, path, dev.Token)}, want)
	}
	for _, status := range []string{"downloading", "activating", "healthy"} {
		body := map[string]any{"appUuid": app.ID, "sequence": dep.Sequence, "status": status}
		if status == "healthy" {
			body["observedGeneration"] = 1
		}
		device("POST", "/device/ack", body, 200)
	}
	call("POST", "/admin/grants", map[string]any{"appId": app.ID, "capability": "backend", "decision": "allow", "confirm": true}, admin, 201)

	var hits atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "chat/completions") {
			io.WriteString(w, `{"model":"test","choices":[{"message":{"content":"ok"},"finish_reason":"stop"}]}`)
		} else {
			io.WriteString(w, `{"ok":true}`)
		}
	}))
	defer upstream.Close()
	s.providers.HTTP = func(providers.Provider) *http.Client { return upstream.Client() }
	call("POST", "/admin/providers", map[string]any{"alias": "fake-provider", "kind": "llm", "driver": "openai", "baseUrl": upstream.URL, "model": "test", "options": map[string]any{"allowPrivate": true}}, admin, 200)
	call("POST", "/admin/connections", map[string]any{"alias": "echo-svc", "origin": upstream.URL, "pathPrefixes": []string{"/api"}, "methods": []string{"POST"}, "allowPrivate": true, "allowedCidrs": []string{"127.0.0.0/8"}, "maxBytes": 4096, "timeoutMs": 5000, "appIds": []string{app.ID}}, admin, 200)
	for _, cap := range []string{"connections", "ai.chat", "jobs.submit"} {
		call("POST", "/admin/grants", map[string]any{"appId": app.ID, "capability": cap, "decision": "allow", "confirm": true}, admin, 201)
	}
	files, err := filepath.Glob("../../protocol/fixtures/outbox-replay/*.json")
	if err != nil || len(files) != 4 {
		t.Fatalf("fixtures: %v %v", files, err)
	}
	for _, file := range files {
		t.Run(filepath.Base(file), func(t *testing.T) {
			raw, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			var fixture struct {
				Request struct {
					Method  string            `json:"method"`
					Path    string            `json:"path"`
					Query   map[string]string `json:"query"`
					Headers map[string]string `json:"headers"`
					Body    map[string]any    `json:"body"`
				} `json:"request"`
			}
			if err = json.Unmarshal(raw, &fixture); err != nil {
				t.Fatal(err)
			}
			req := fixture.Request
			path := strings.ReplaceAll(req.Path, "{{appUuid}}", app.ID)
			path = strings.TrimPrefix(path, "/api/v1")
			query := url.Values{}
			for k, v := range req.Query {
				query.Set(k, strings.ReplaceAll(v, "{{appUuid}}", app.ID))
			}
			if len(query) > 0 {
				path += "?" + query.Encode()
			}
			send := func(body any) (int, []byte) {
				t.Helper()
				data, _ := json.Marshal(body)
				r, err := http.NewRequest(req.Method, base+"/api/v1"+path, bytes.NewReader(data))
				if err != nil {
					t.Fatal(err)
				}
				r.Header.Set("Content-Type", "application/json")
				r.Header.Set("Authorization", "DPoP "+dev.Token)
				r.Header.Set("DPoP", proof(req.Method, path, dev.Token))
				for k, v := range req.Headers {
					r.Header.Set(k, v)
				}
				resp, err := client.Do(r)
				if err != nil {
					t.Fatal(err)
				}
				defer resp.Body.Close()
				b, _ := io.ReadAll(resp.Body)
				return resp.StatusCode, b
			}
			before := hits.Load()
			status, first := send(req.Body)
			if status < 200 || status >= 300 {
				t.Fatalf("first: %d %s", status, first)
			}
			firstStatus := status
			after := hits.Load()
			if strings.Contains(file, "connections") || strings.Contains(file, "ai.chat") {
				if after != before+1 {
					t.Fatalf("upstream calls: %d -> %d", before, after)
				}
			}
			status, second := send(req.Body)
			if strings.Contains(file, "jobs.submit") {
				// ARCHITECTURE §Submit step 1: a replay returns the existing job, whose
				// state may have advanced (the runner can claim it between the two
				// calls), so the identity is stable, not the bytes. RR31-007 pins the
				// status pair too: internal/jobs/routes.go answers a fresh submit with 201
				// and a replay of the same key with 200 (the existing row is returned, nothing
				// was created), so "some 2xx" was the only thing the old assertion required and
				// any other code pair would have passed. The exact pair is the contract; equality
				// would contradict routes.go:123, where the replay branch deliberately says 200.
				var a, b struct{ ID, AppID, Type string }
				if firstStatus != http.StatusCreated || status != http.StatusOK {
					t.Fatalf("replay status: first %d, replay %d, want 201 then 200", firstStatus, status)
				}
				if status < 200 || status >= 300 || json.Unmarshal(first, &a) != nil || json.Unmarshal(second, &b) != nil ||
					a.ID == "" || a != b {
					t.Fatalf("replay: %d first=%s second=%s", status, first, second)
				}
			} else if status != firstStatus || status < 200 || status >= 300 || !bytes.Equal(first, second) {
				t.Fatalf("replay: %d first=%s second=%s", status, first, second)
			}
			if hits.Load() != after {
				t.Fatal("replay called upstream")
			}
			if strings.Contains(file, "jobs.submit") {
				req.Body["payload"] = map[string]any{"text": "changed"}
			} else if strings.Contains(file, "ai.chat") {
				req.Body["messages"] = []any{map[string]any{"role": "user", "content": "changed"}}
			} else if strings.Contains(file, "connections") {
				req.Body["body"] = map[string]any{"text": "changed"}
			} else {
				req.Body["text"] = "changed"
			}
			status, conflict := send(req.Body)
			if status != 409 || !strings.Contains(string(conflict), "CONFLICT") {
				t.Fatalf("conflict: %d %s", status, conflict)
			}
			if hits.Load() != after {
				t.Fatal("conflict called upstream")
			}
			if strings.Contains(file, "jobs.submit") {
				var count int
				if err := s.db.QueryRow("SELECT count(*) FROM jobs WHERE app_id = ?", app.ID).Scan(&count); err != nil || count != 1 {
					t.Fatalf("job rows = %d, error = %v", count, err)
				}
			}
			if strings.Contains(file, "backend.request") {
				req.Headers["Idempotency-Key"] = "fake-backend-probe"
				status, probe := send(req.Body)
				if status != 200 || !strings.Contains(string(probe), `"count":2`) {
					t.Fatalf("backend invocation count: %d %s", status, probe)
				}
			}
		})
	}
}
