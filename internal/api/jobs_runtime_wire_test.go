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
	"strings"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
)

func uploadJobsGeneration(t *testing.T, client *http.Client, base, token, app, appKey, kind string, bundle []byte) {
	t.Helper()
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	draft, _ := json.Marshal(map[string]any{"appId": appKey, "runtimeRange": ">=1.0.0", "sdkVersion": "1.0.0", "targets": []string{"watchos"}, "entryKind": "script", "storageSchemaVersion": 1, "requestedCapabilities": []string{"backend", "jobs.submit"}, "backend": map[string]any{"kind": "wasm-js", "jobs": []any{map[string]any{"type": kind, "safeToRetry": true}}}})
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

func TestJobsRuntimeWiredDevice(t *testing.T) {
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
	bundle := []byte(`globalThis.__smushBackend = {jobs:{research: async (input, ctx) => { await ctx.db.set("research", input); return {saved:input}; }}, handle: async (req,ctx) => ({status:200,body:await ctx.db.get("research")})};`)
	uploadJobsGeneration(t, client, base, token, app.ID, "com.example.jobruntime", "research", bundle)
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
	checkDenied := func() {
		for _, c := range []struct {
			method, path string
			body         any
		}{
			{"POST", "/apps/" + app.ID + "/jobs", map[string]any{"type": "research", "idempotencyKey": "denied", "payload": map[string]any{}}},
			{"GET", "/apps/" + app.ID + "/jobs", nil}, {"GET", "/jobs/fake?app=" + app.ID, nil}, {"POST", "/jobs/fake/cancel?app=" + app.ID, nil},
		} {
			raw := device(c.method, c.path, c.body, 403)
			var envelope struct {
				Error struct {
					Code      string `json:"code"`
					Message   string `json:"message"`
					Retryable bool   `json:"retryable"`
				} `json:"error"`
				RequestID string `json:"requestId"`
			}
			if err := json.Unmarshal(raw, &envelope); err != nil || envelope.Error.Code != "DENIED" || envelope.Error.Message == "" || envelope.Error.Retryable || envelope.RequestID == "" {
				t.Fatalf("denial: %s (%v)", raw, err)
			}
		}
	}
	grant := func(decision string) string {
		var g struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(call("POST", "/admin/grants", map[string]any{"appId": app.ID, "capability": "jobs.submit", "decision": decision, "confirm": true}, admin, 201), &g); err != nil {
			t.Fatal(err)
		}
		return g.ID
	}
	checkDenied() // missing
	denied := grant("deny")
	checkDenied()
	call("POST", "/admin/grants/"+denied+"/revoke", nil, admin, 200)
	allowed := grant("allow")
	call("POST", "/admin/grants/"+allowed+"/revoke", nil, admin, 200)
	checkDenied()
	grant("allow")
	bad := device("POST", "/apps/"+app.ID+"/jobs", map[string]any{"type": "nope", "idempotencyKey": "bad", "payload": map[string]any{}}, 400)
	if !strings.Contains(string(bad), "INVALID_ARGUMENT") {
		t.Fatalf("bad kind: %s", bad)
	}
	var job struct {
		ID     string          `json:"id"`
		State  string          `json:"state"`
		Result json.RawMessage `json:"result"`
	}
	if err := json.Unmarshal(device("POST", "/apps/"+app.ID+"/jobs", map[string]any{"type": "research", "idempotencyKey": "good", "payload": map[string]any{"idea": "hello"}}, 201), &job); err != nil {
		t.Fatal(err)
	}
	s.jobRunner.Poll = 10 * time.Millisecond
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- s.jobRunner.Run(runCtx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	deadline := time.Now().Add(60 * time.Second) // wazero compiles QuickJS slowly under -race
	for {
		if err := json.Unmarshal(device("GET", "/jobs/"+job.ID+"?app="+app.ID, nil, 200), &job); err != nil {
			t.Fatal(err)
		}
		if job.State == "succeeded" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("job: %+v", job)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if string(job.Result) != `{"saved":{"idea":"hello"}}` {
		t.Fatalf("result: %s", job.Result)
	}
	got := device("GET", "/apps/"+app.ID+"/backend/research", nil, 200)
	if strings.TrimSpace(string(got)) != `{"status":200,"body":{"idea":"hello"}}` {
		t.Fatalf("backend db: %s", got)
	}
}
