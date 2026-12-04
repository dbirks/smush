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
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/build"
	"github.com/dbirks/smush/internal/config"
	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/jobs"
	"github.com/go-jose/go-jose/v4"
	"mime/multipart"
)

type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// TestJobsRestartReclaimsInFlightAndIdempotency verifies AC-11 server-side job durability:
//   - A device submits a job with an idempotencyKey and a worker claims it.
//   - The server is closed mid-flight before the handler completes (close-without-complete,
//     which leaves the running lease uncompleted in SQLite in place of an external SIGKILL).
//   - A new server reopened on the same data paths reclaims the expired lease and finishes the
//     job exactly once.
//   - Replaying the same POST /apps/{id}/jobs with the same idempotencyKey returns 200 OK with
//     the original job ID and does not create or execute a second job; reusing the key with a
//     different payload returns 409 CONFLICT.
func TestJobsRestartReclaimsInFlightAndIdempotency(t *testing.T) {
	paths := testPaths(t)
	clk := &testClock{now: time.Date(2026, 2, 5, 6, 7, 8, 0, time.UTC)}
	ctx := context.Background()

	// Start server 1 with a job handler that signals start and blocks until shutdown without completing.
	listen1 := freePort(t)
	preview1 := freePort(t)
	ctx1, cancel1 := context.WithCancel(ctx)
	s1, err := New(ctx1, Options{
		Paths:  paths,
		Server: config.Server{Listen: listen1, PreviewListen: preview1, LogLevel: "info"},
		Now:    clk.Now,
	})
	if err != nil {
		cancel1()
		t.Fatal(err)
	}

	s1.jobsQueue.RegisterKind("restart.safe", jobs.KindPolicy{SafeToRetry: true})
	s1.jobRunner.Lease = 2 * time.Second
	s1.jobRunner.Poll = 15 * time.Millisecond

	started := make(chan struct{})
	var startOnce sync.Once
	var s1Attempts atomic.Int32
	s1.jobRunner.Fallback = func(jobCtx context.Context, _ *jobs.Job) (json.RawMessage, error) {
		s1Attempts.Add(1)
		startOnce.Do(func() { close(started) })
		<-jobCtx.Done()
		return nil, jobCtx.Err()
	}

	errCh1 := make(chan error, 1)
	go func() { errCh1 <- s1.Run(ctx1) }()
	s1Stopped := false
	stopS1 := func() {
		if s1Stopped {
			return
		}
		s1Stopped = true
		cancel1()
		select {
		case err := <-errCh1:
			if err != nil {
				t.Fatalf("server 1 Run error: %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("server 1 Run did not shut down in time")
		}
	}
	defer stopS1()

	adminURL1 := "http://" + listen1
	waitHealthy(t, adminURL1+"/healthz")

	boot, _, err := s1.Bootstrap(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s1.auth.RedeemBootstrap(ctx, boot, "jobs-restart"); err != nil {
		t.Fatal(err)
	}
	var adminID string
	if err := s1.db.QueryRow(`SELECT id FROM administrators WHERE username='admin'`).Scan(&adminID); err != nil {
		t.Fatal(err)
	}
	adminTok, err := s1.auth.CreateToken(ctx, adminID, "jobs-restart-adm", []string{"admin"}, nil, time.Hour)
	if err != nil {
		t.Fatal(err)
	}

	httpClient := &http.Client{Timeout: 5 * time.Second}
	doHTTP := func(baseURL, method, path string, body io.Reader, contentType string, headers map[string]string, want int) []byte {
		t.Helper()
		req, err := http.NewRequest(method, baseURL+"/api/v1"+path, body)
		if err != nil {
			t.Fatal(err)
		}
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := httpClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != want {
			t.Fatalf("%s %s: status=%d want=%d body=%s", method, path, resp.StatusCode, want, b)
		}
		return b
	}
	adminCall := func(baseURL, method, path string, body any, want int) []byte {
		t.Helper()
		var r io.Reader
		ct := ""
		if body != nil {
			b, _ := json.Marshal(body)
			r = bytes.NewReader(b)
			ct = "application/json"
		}
		return doHTTP(baseURL, method, path, r, ct, map[string]string{"Authorization": "Bearer " + adminTok}, want)
	}

	// Register app, generation 1, enroll device, and create a deployment so the device can submit jobs.
	projDir := t.TempDir()
	for name, content := range map[string]string{
		"smush.toml": "schema = 1\nid = \"com.example.jobsrestart\"\nname = \"JobsRestart\"\nentry = \"main.js\"\nentry_kind = \"script\"\ntargets = [\"watchos\"]\n",
		"main.js":    "export default function main() { return 'ok'; }\n",
	} {
		if err := os.WriteFile(filepath.Join(projDir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	proj, err := build.LoadProject(projDir)
	if err != nil {
		t.Fatal(err)
	}
	bundleRes, err := build.Bundle(ctx, proj, build.Options{Target: "watchos"})
	if err != nil {
		t.Fatal(err)
	}

	var app struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(adminCall(adminURL1, http.MethodPost, "/apps", map[string]any{
		"appId": "com.example.jobsrestart",
		"name":  "JobsRestart",
	}, http.StatusCreated), &app); err != nil {
		t.Fatal(err)
	}

	var upload bytes.Buffer
	mw := multipart.NewWriter(&upload)
	if err := mw.WriteField("manifestDraft", `{"appId":"com.example.jobsrestart","runtimeRange":">=1.0.0","sdkVersion":"1.0.0","targets":["watchos"],"entryKind":"script","storageSchemaVersion":1,"requestedCapabilities":["jobs.submit"],"backend":{"kind":"wasm-js","jobs":[{"type":"restart.safe","safeToRetry":true}]}}`); err != nil {
		t.Fatal(err)
	}
	part, err := mw.CreateFormFile("bundle", "entry.js")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(bundleRes.Bundle); err != nil {
		t.Fatal(err)
	}
	backendPart, err := mw.CreateFormFile("backend", "backend.js")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := backendPart.Write([]byte(`globalThis.__smushBackend = {jobs:{"restart.safe": () => null}};`)); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	doHTTP(adminURL1, http.MethodPost, "/apps/"+app.ID+"/generations", &upload, mw.FormDataContentType(),
		map[string]string{"Authorization": "Bearer " + adminTok}, http.StatusCreated)

	devKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	var jtiSeq int
	makeProof := func(baseURL, method, path, accessToken string) string {
		t.Helper()
		jtiSeq++
		signer, err := jose.NewSigner(
			jose.SigningKey{Algorithm: jose.ES256, Key: devKey},
			(&jose.SignerOptions{}).WithType("dpop+jwt").WithHeader("jwk", jose.JSONWebKey{Key: &devKey.PublicKey}),
		)
		if err != nil {
			t.Fatal(err)
		}
		pathOnly, _, _ := strings.Cut(path, "?")
		claims := map[string]any{
			"jti": fmt.Sprintf("jobs-jti-%d", jtiSeq),
			"htm": method,
			"htu": baseURL + "/api/v1" + pathOnly,
			"iat": clk.Now().Unix(),
		}
		if accessToken != "" {
			h := sha256.Sum256([]byte(accessToken))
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

	enrollBody, _ := json.Marshal(map[string]any{
		"publicJwk":      jose.JSONWebKey{Key: &devKey.PublicKey},
		"label":          "watch-jobs",
		"platform":       "watchos",
		"runtimeVersion": "1.0.0",
		"nonce":          "jobs-nonce",
	})
	var enrollOut struct {
		DeviceCode string `json:"deviceCode"`
		UserPhrase string `json:"userPhrase"`
	}
	if err := json.Unmarshal(doHTTP(adminURL1, http.MethodPost, "/enrollments", bytes.NewReader(enrollBody), "application/json", nil, http.StatusCreated), &enrollOut); err != nil {
		t.Fatal(err)
	}
	adminCall(adminURL1, http.MethodPost, "/admin/enrollments/approve-phrase", map[string]any{"phrase": enrollOut.UserPhrase}, http.StatusOK)

	pollBody, _ := json.Marshal(map[string]any{"deviceCode": enrollOut.DeviceCode})
	var devTokens struct {
		DeviceID    string `json:"deviceId"`
		AccessToken string `json:"accessToken"`
	}
	pollResp := doHTTP(adminURL1, http.MethodPost, "/enrollments/poll", bytes.NewReader(pollBody), "application/json",
		map[string]string{"DPoP": makeProof(adminURL1, http.MethodPost, "/enrollments/poll", "")}, http.StatusOK)
	if err := json.Unmarshal(pollResp, &devTokens); err != nil {
		t.Fatal(err)
	}

	var dep struct {
		Sequence int64 `json:"sequence"`
	}
	if err := json.Unmarshal(adminCall(adminURL1, http.MethodPost, "/apps/"+app.ID+"/deployments", map[string]any{"deviceId": devTokens.DeviceID, "generation": 1}, http.StatusCreated), &dep); err != nil {
		t.Fatal(err)
	}

	deviceCall := func(baseURL, method, path string, body any, want int) []byte {
		t.Helper()
		var r io.Reader
		ct := ""
		if body != nil {
			b, _ := json.Marshal(body)
			r = bytes.NewReader(b)
			ct = "application/json"
		}
		return doHTTP(baseURL, method, path, r, ct, map[string]string{
			"Authorization": "DPoP " + devTokens.AccessToken,
			"DPoP":          makeProof(baseURL, method, path, devTokens.AccessToken),
		}, want)
	}

	for _, status := range []string{"downloading", "activating", "healthy"} {
		body := map[string]any{"appUuid": app.ID, "sequence": dep.Sequence, "status": status}
		if status == "healthy" {
			body["observedGeneration"] = 1
		}
		deviceCall(adminURL1, http.MethodPost, "/device/ack", body, http.StatusOK)
	}

	adminCall(adminURL1, http.MethodPost, "/admin/grants", map[string]any{"appId": app.ID, "capability": "jobs.submit", "decision": "allow", "confirm": true}, http.StatusCreated)

	// Device submits a job with a stable idempotencyKey.
	const idemKey = "ac11-outbox-key-1"
	submitPayload := map[string]any{
		"type":           "restart.safe",
		"idempotencyKey": idemKey,
		"payload":        map[string]any{"note": "durable-capture"},
	}
	type jobResp struct {
		ID      string          `json:"id"`
		State   string          `json:"state"`
		Attempt int             `json:"attempt"`
		Result  json.RawMessage `json:"result"`
	}
	var submitted jobResp
	if err := json.Unmarshal(deviceCall(adminURL1, http.MethodPost, "/apps/"+app.ID+"/jobs", submitPayload, http.StatusCreated), &submitted); err != nil {
		t.Fatal(err)
	}
	if submitted.ID == "" {
		t.Fatal("expected non-empty job id")
	}

	// Wait until server 1's worker has claimed the job and is running inside the handler.
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("server 1 worker did not claim job in time")
	}

	var midFlight jobResp
	if err := json.Unmarshal(deviceCall(adminURL1, http.MethodGet, "/jobs/"+submitted.ID+"?app="+app.ID, nil, http.StatusOK), &midFlight); err != nil {
		t.Fatal(err)
	}
	if midFlight.State != "running" || midFlight.Attempt != 1 {
		t.Fatalf("mid-flight job = %+v, want state=running attempt=1", midFlight)
	}

	// Close server 1 mid-flight without completing the job.
	stopS1()

	// Advance clock past server 1's 2s lease, then reopen server 2 on the same data paths.
	clk.Advance(5 * time.Second)

	listen2 := freePort(t)
	preview2 := freePort(t)
	ctx2, cancel2 := context.WithCancel(ctx)
	s2, err := New(ctx2, Options{
		Paths:  paths,
		Server: config.Server{Listen: listen2, PreviewListen: preview2, LogLevel: "info"},
		Now:    clk.Now,
	})
	if err != nil {
		cancel2()
		t.Fatal(err)
	}
	s2.jobsQueue.RegisterKind("restart.safe", jobs.KindPolicy{SafeToRetry: true})
	s2.jobRunner.Poll = 15 * time.Millisecond

	var completions atomic.Int32
	s2.jobRunner.Fallback = func(_ context.Context, j *jobs.Job) (json.RawMessage, error) {
		completions.Add(1)
		if j.ID != submitted.ID || j.Attempt != 2 {
			t.Errorf("reclaimed job = %+v, want id=%s attempt=2", j, submitted.ID)
		}
		return json.RawMessage(`{"ok":true,"worker":"s2"}`), nil
	}

	errCh2 := make(chan error, 1)
	go func() { errCh2 <- s2.Run(ctx2) }()
	defer func() {
		cancel2()
		select {
		case err := <-errCh2:
			if err != nil {
				t.Fatalf("server 2 Run error: %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("server 2 Run did not shut down in time")
		}
	}()

	adminURL2 := "http://" + listen2
	waitHealthy(t, adminURL2+"/healthz")

	// Poll until server 2 reclaims and completes the job.
	var finished jobResp
	deadline := time.Now().Add(5 * time.Second)
	for {
		raw := deviceCall(adminURL2, http.MethodGet, "/jobs/"+submitted.ID+"?app="+app.ID, nil, http.StatusOK)
		if err := json.Unmarshal(raw, &finished); err != nil {
			t.Fatal(err)
		}
		if finished.State == "succeeded" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("reclaimed job did not succeed in time: %s", raw)
		}
		time.Sleep(20 * time.Millisecond)
	}

	if finished.Attempt != 2 || string(finished.Result) != `{"ok":true,"worker":"s2"}` {
		t.Fatalf("finished job = %+v", finished)
	}
	if s1Attempts.Load() != 1 || completions.Load() != 1 {
		t.Fatalf("attempts/completions = %d/%d, want 1/1", s1Attempts.Load(), completions.Load())
	}

	// Replaying the same submit with the same Idempotency-Key returns 200 OK with the same job ID.
	var replayed jobResp
	if err := json.Unmarshal(deviceCall(adminURL2, http.MethodPost, "/apps/"+app.ID+"/jobs", submitPayload, http.StatusOK), &replayed); err != nil {
		t.Fatal(err)
	}
	if replayed.ID != submitted.ID || replayed.State != "succeeded" {
		t.Fatalf("replayed job = %+v, want id=%s succeeded", replayed, submitted.ID)
	}

	// Reusing the same Idempotency-Key with a different payload returns 409 CONFLICT.
	conflictBytes := deviceCall(adminURL2, http.MethodPost, "/apps/"+app.ID+"/jobs", map[string]any{
		"type":           "restart.safe",
		"idempotencyKey": idemKey,
		"payload":        map[string]any{"note": "different-payload"},
	}, http.StatusConflict)
	var conflictEnv struct {
		Error *httpx.Problem `json:"error"`
	}
	if err := json.Unmarshal(conflictBytes, &conflictEnv); err != nil || conflictEnv.Error == nil || conflictEnv.Error.Code != httpx.CodeConflict {
		t.Fatalf("conflict response = %s, want CONFLICT", conflictBytes)
	}

	// Exactly one job exists in the app's job list and handler still completed only once.
	var listOut struct {
		Items []jobResp `json:"items"`
	}
	if err := json.Unmarshal(deviceCall(adminURL2, http.MethodGet, "/apps/"+app.ID+"/jobs", nil, http.StatusOK), &listOut); err != nil {
		t.Fatal(err)
	}
	if len(listOut.Items) != 1 || listOut.Items[0].ID != submitted.ID {
		t.Fatalf("jobs list after restart+replay = %+v, want single job %s", listOut.Items, submitted.ID)
	}
	if completions.Load() != 1 {
		t.Fatalf("handler completions = %d, want 1", completions.Load())
	}
}
