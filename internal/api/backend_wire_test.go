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
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/build"
	"github.com/go-jose/go-jose/v4"
)

func TestBackendDemoEndToEnd(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	s, err := New(ctx, Options{Paths: testPaths(t), Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	boot, _, err := s.Bootstrap(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.auth.RedeemBootstrap(ctx, boot, "test"); err != nil {
		t.Fatal(err)
	}
	var adminID string
	if err = s.db.QueryRow(`SELECT id FROM administrators WHERE username='admin'`).Scan(&adminID); err != nil {
		t.Fatal(err)
	}
	adminTok, err := s.auth.CreateToken(ctx, adminID, "admin-tok", []string{"admin"}, nil, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	noScopeTok, err := s.auth.CreateToken(ctx, adminID, "logs-only", []string{"logs.read"}, nil, time.Hour)
	if err != nil {
		t.Fatal(err)
	}

	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	doHTTP := func(method, path string, body io.Reader, contentType string, headers map[string]string) (int, []byte) {
		t.Helper()
		req, err := http.NewRequest(method, ts.URL+"/api/v1"+path, body)
		if err != nil {
			t.Fatal(err)
		}
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, b
	}

	adminCall := func(method, path string, body any, want int) []byte {
		t.Helper()
		var r io.Reader
		ct := ""
		if body != nil {
			b, _ := json.Marshal(body)
			r = bytes.NewReader(b)
			ct = "application/json"
		}
		status, resp := doHTTP(method, path, r, ct, map[string]string{"Authorization": "Bearer " + adminTok})
		if status != want {
			t.Fatalf("%s %s: status=%d want=%d body=%s", method, path, status, want, resp)
		}
		return resp
	}

	// Build examples/backend-demo backend bundle with internal/build.BundleBackend.
	t.Setenv("SMUSH_BUILD_SKIP_FROZEN_INSTALL", "1")
	repoRoot := filepath.Join("..", "..")
	demoDir := filepath.Join(repoRoot, "examples", "backend-demo")
	tmpProj := t.TempDir()
	copyFile := func(src, dst string) {
		t.Helper()
		b, err := os.ReadFile(src)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dst, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	copyFile(filepath.Join(demoDir, "smush.toml"), filepath.Join(tmpProj, "smush.toml"))
	copyFile(filepath.Join(demoDir, "backend", "handler.ts"), filepath.Join(tmpProj, "backend", "handler.ts"))
	// Bundle @smush/server from its TypeScript source (no imports) so `go test` does not need a prior pnpm build.
	copyFile(filepath.Join(repoRoot, "packages", "server", "src", "index.ts"), filepath.Join(tmpProj, "node_modules", "@smush", "server", "src", "index.ts"))
	if err := os.WriteFile(filepath.Join(tmpProj, "node_modules", "@smush", "server", "package.json"),
		[]byte(`{"name":"@smush/server","version":"0.1.0","private":true,"type":"module","exports":{".":{"import":"./src/index.ts"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(tmpProj, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmpProj, "src", "main.ts"), []byte("export default function() {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmpProj, "pnpm-lock.yaml"), []byte("lockfileVersion: '9.0'\npackages:\n  '@smush/server@0.1.0': {}\nsnapshots:\n  '@smush/server@0.1.0': {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	proj, err := build.LoadProject(tmpProj)
	if err != nil {
		t.Fatal(err)
	}
	frontRes, err := build.Bundle(ctx, proj, build.Options{Target: "watchos"})
	if err != nil {
		t.Fatal(err)
	}
	backRes, err := build.BundleBackend(ctx, proj, build.Options{Target: "preview"})
	if err != nil {
		t.Fatal(err)
	}

	// Register app & upload generation 1.
	var app struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(adminCall("POST", "/apps", map[string]any{
		"appId": proj.Manifest.ID,
		"name":  proj.Manifest.Name,
	}, 201), &app); err != nil {
		t.Fatal(err)
	}

	uploadGen := func(appID, appKey string, entry, backendJS []byte) int64 {
		t.Helper()
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		draft, _ := json.Marshal(map[string]any{
			"appId":                 appKey,
			"runtimeRange":          ">=1.0.0",
			"sdkVersion":            "1.0.0",
			"targets":               []string{"watchos", "preview"},
			"entryKind":             "script",
			"requestedCapabilities": []string{"backend"},
			"storageSchemaVersion":  1,
			"backend":               map[string]any{"kind": "wasm-js"},
		})
		if err := mw.WriteField("manifestDraft", string(draft)); err != nil {
			t.Fatal(err)
		}
		bp, err := mw.CreateFormFile("bundle", "entry.js")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := bp.Write(entry); err != nil {
			t.Fatal(err)
		}
		bep, err := mw.CreateFormFile("backend", "backend.js")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := bep.Write(backendJS); err != nil {
			t.Fatal(err)
		}
		if err := mw.Close(); err != nil {
			t.Fatal(err)
		}
		status, resp := doHTTP("POST", "/apps/"+appID+"/generations", &buf, mw.FormDataContentType(), map[string]string{
			"Authorization": "Bearer " + adminTok,
		})
		if status != 201 {
			t.Fatalf("upload generation: status=%d body=%s", status, resp)
		}
		var out struct {
			Generation int64 `json:"generation"`
		}
		if err := json.Unmarshal(resp, &out); err != nil {
			t.Fatal(err)
		}
		return out.Generation
	}

	gen1 := uploadGen(app.ID, proj.Manifest.ID, frontRes.Bundle, backRes.Bundle)
	if gen1 != 1 {
		t.Fatalf("gen1 = %d, want 1", gen1)
	}

	// Enroll a DPoP device.
	devKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	jtiSeq := 0
	makeProof := func(method, path, accessToken string) string {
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
			"jti": strings.Repeat("j", 4) + string(rune('a'+jtiSeq%26)) + "-" + time.Now().Format("150405.000000"),
			"htm": method,
			"htu": ts.URL + "/api/v1" + pathOnly,
			"iat": now.Unix(),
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

	enrollResp := func() (deviceID, accessTok string) {
		b, _ := json.Marshal(map[string]any{
			"publicJwk":      jose.JSONWebKey{Key: &devKey.PublicKey},
			"label":          "watch-e2e",
			"platform":       "watchos",
			"runtimeVersion": "1.0.0",
			"nonce":          "n1",
		})
		st, rb := doHTTP("POST", "/enrollments", bytes.NewReader(b), "application/json", nil)
		if st != 201 {
			t.Fatalf("enroll: %d %s", st, rb)
		}
		var e struct {
			DeviceCode string `json:"deviceCode"`
			UserPhrase string `json:"userPhrase"`
		}
		_ = json.Unmarshal(rb, &e)
		adminCall("POST", "/admin/enrollments/approve-phrase", map[string]any{"phrase": e.UserPhrase}, 200)
		pb, _ := json.Marshal(map[string]any{"deviceCode": e.DeviceCode})
		st, rb = doHTTP("POST", "/enrollments/poll", bytes.NewReader(pb), "application/json", map[string]string{
			"DPoP": makeProof("POST", "/enrollments/poll", ""),
		})
		if st != 200 {
			t.Fatalf("poll: %d %s", st, rb)
		}
		var tok struct {
			DeviceID    string `json:"deviceId"`
			AccessToken string `json:"accessToken"`
		}
		_ = json.Unmarshal(rb, &tok)
		return tok.DeviceID, tok.AccessToken
	}

	deviceID, devTok := enrollResp()

	deviceCall := func(method, path string, body any, idempKey string) (int, []byte) {
		t.Helper()
		var r io.Reader
		ct := ""
		if body != nil {
			b, _ := json.Marshal(body)
			r = bytes.NewReader(b)
			ct = "application/json"
		}
		hdrs := map[string]string{
			"Authorization": "DPoP " + devTok,
			"DPoP":          makeProof(method, path, devTok),
		}
		if idempKey != "" {
			hdrs["Idempotency-Key"] = idempKey
		}
		return doHTTP(method, path, r, ct, hdrs)
	}

	// Device without deployment -> 403.
	if st, rb := deviceCall("POST", "/apps/"+app.ID+"/backend/notes", map[string]any{"text": "nope"}, "idem-1001"); st != 403 {
		t.Fatalf("un-deployed device status = %d (%s), want 403", st, rb)
	}

	// Stage deployment (still queued, not healthy) -> 403.
	var dep struct {
		Sequence int64 `json:"sequence"`
	}
	if err := json.Unmarshal(adminCall("POST", "/apps/"+app.ID+"/deployments", map[string]any{
		"deviceId":   deviceID,
		"generation": gen1,
	}, 201), &dep); err != nil {
		t.Fatal(err)
	}
	if st, rb := deviceCall("POST", "/apps/"+app.ID+"/backend/notes", map[string]any{"text": "queued"}, "idem-1002"); st != 403 {
		t.Fatalf("queued deployment device status = %d (%s), want 403", st, rb)
	}

	// Device acks downloading -> activating -> healthy, still no backend grant -> 403.
	for _, st := range []string{"downloading", "activating", "healthy"} {
		payload := map[string]any{
			"appUuid":  app.ID,
			"sequence": dep.Sequence,
			"status":   st,
		}
		if st == "healthy" {
			payload["observedGeneration"] = gen1
		}
		if code, rb := deviceCall("POST", "/device/ack", payload, ""); code != 200 {
			t.Fatalf("ack %s: %d %s", st, code, rb)
		}
	}
	if st, rb := deviceCall("POST", "/apps/"+app.ID+"/backend/notes", map[string]any{"text": "no-grant"}, "idem-1003"); st != 403 {
		t.Fatalf("ungranted device status = %d (%s), want 403", st, rb)
	}

	// Grant backend capability.
	adminCall("POST", "/admin/grants", map[string]any{
		"appId":      app.ID,
		"capability": "backend",
		"decision":   "allow",
		"confirm":    true,
	}, 201)

	// 1. Admin invokes POST /notes -> note-0001.
	var bResp struct {
		Status  int               `json:"status"`
		Headers map[string]string `json:"headers"`
		Body    json.RawMessage   `json:"body"`
	}
	if err := json.Unmarshal(adminCall("POST", "/apps/"+app.ID+"/backend/notes", map[string]any{"text": "from admin"}, 200), &bResp); err != nil {
		t.Fatal(err)
	}
	if bResp.Status != 200 || !strings.Contains(string(bResp.Body), `"note-0001"`) {
		t.Fatalf("admin post response = %+v body=%s", bResp, bResp.Body)
	}

	// 2. Authorized device invokes POST /notes -> note-0002.
	st, rb := deviceCall("POST", "/apps/"+app.ID+"/backend/notes", map[string]any{"text": "from device"}, "idem-note-0002")
	if st != 200 {
		t.Fatalf("device post: %d %s", st, rb)
	}
	if err := json.Unmarshal(rb, &bResp); err != nil {
		t.Fatal(err)
	}
	if bResp.Status != 200 || !strings.Contains(string(bResp.Body), `"note-0002"`) {
		t.Fatalf("device post response = %+v body=%s", bResp, bResp.Body)
	}

	// Idempotent replay returns note-0002 without creating note-0003.
	st, rb2 := deviceCall("POST", "/apps/"+app.ID+"/backend/notes", map[string]any{"text": "from device"}, "idem-note-0002")
	if st != 200 || string(rb2) != string(rb) {
		t.Fatalf("idempotent replay: %d %s (want %s)", st, rb2, rb)
	}
	// Reusing Idempotency-Key with different body -> 409 CONFLICT.
	if st, rb := deviceCall("POST", "/apps/"+app.ID+"/backend/notes", map[string]any{"text": "different"}, "idem-note-0002"); st != 409 {
		t.Fatalf("idempotent conflict: %d %s, want 409", st, rb)
	}

	// 3. Device reads persisted state via GET /notes -> sees both note-0001 and note-0002.
	st, rb = deviceCall("GET", "/apps/"+app.ID+"/backend/notes", nil, "")
	if st != 200 {
		t.Fatalf("device get notes: %d %s", st, rb)
	}
	if err := json.Unmarshal(rb, &bResp); err != nil {
		t.Fatal(err)
	}
	var notesOut struct {
		Notes []struct {
			ID   string `json:"id"`
			Text string `json:"text"`
		} `json:"notes"`
	}
	if err := json.Unmarshal(bResp.Body, &notesOut); err != nil {
		t.Fatal(err)
	}
	if len(notesOut.Notes) != 2 || notesOut.Notes[0].ID != "note-0001" || notesOut.Notes[1].ID != "note-0002" {
		t.Fatalf("persisted notes = %+v", notesOut.Notes)
	}

	// ?generation=1 allowed, ?generation=2 forbidden for device.
	if st, _ := deviceCall("GET", "/apps/"+app.ID+"/backend/notes?generation=1", nil, ""); st != 200 {
		t.Fatalf("device generation=1 status = %d, want 200", st)
	}
	if st, rb := deviceCall("GET", "/apps/"+app.ID+"/backend/notes?generation=2", nil, ""); st != 403 {
		t.Fatalf("device generation=2 status = %d (%s), want 403", st, rb)
	}

	// Unauthorized admin checks -> 403, anonymous -> 401.
	if st, _ := doHTTP("POST", "/apps/"+app.ID+"/backend/notes", strings.NewReader(`{"text":"anon"}`), "application/json", nil); st != 401 {
		t.Fatalf("anonymous status = %d, want 401", st)
	}
	if st, _ := doHTTP("POST", "/apps/"+app.ID+"/backend/notes", strings.NewReader(`{"text":"noscope"}`), "application/json", map[string]string{"Authorization": "Bearer " + noScopeTok}); st != 403 {
		t.Fatalf("no dev scope status = %d, want 403", st)
	}
	otherAppTok, err := s.auth.CreateToken(ctx, adminID, "other-app", []string{"admin"}, []string{"018f0000-0000-7000-8000-000000000099"}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if st, _ := doHTTP("POST", "/apps/"+app.ID+"/backend/notes", strings.NewReader(`{"text":"otherapp"}`), "application/json", map[string]string{"Authorization": "Bearer " + otherAppTok}); st != 403 {
		t.Fatalf("wrong app token status = %d, want 403", st)
	}

	// Backend logs appear in /admin/logs with source='backend'.
	var logPage struct {
		Items []struct {
			Source  string `json:"source"`
			Level   string `json:"level"`
			Message string `json:"message"`
		} `json:"items"`
	}
	if err := json.Unmarshal(adminCall("GET", "/admin/logs?app="+app.ID, nil, 200), &logPage); err != nil {
		t.Fatal(err)
	}
	if len(logPage.Items) < 2 || logPage.Items[0].Source != "backend" {
		t.Fatalf("admin logs = %+v", logPage.Items)
	}

	// Runaway handler test: deploy a second app with a loop backend, hit it -> typed TIMEOUT (504),
	// then call the first app again -> still works!
	loopBundle, err := os.ReadFile(filepath.Join("..", "backend", "wasm", "testdata", "loop.js"))
	if err != nil {
		t.Fatal(err)
	}
	var loopApp struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(adminCall("POST", "/apps", map[string]any{
		"appId": "com.example.runaway",
		"name":  "Runaway",
	}, 201), &loopApp); err != nil {
		t.Fatal(err)
	}
	uploadGen(loopApp.ID, "com.example.runaway", frontRes.Bundle, loopBundle)

	st, rb = doHTTP("POST", "/apps/"+loopApp.ID+"/backend/spin", strings.NewReader(`{}`), "application/json", map[string]string{
		"Authorization": "Bearer " + adminTok,
	})
	if st != 504 {
		t.Fatalf("runaway status = %d (%s), want 504", st, rb)
	}
	var errBody struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rb, &errBody); err != nil || errBody.Error.Code != "TIMEOUT" {
		t.Fatalf("runaway error = %s (%v)", rb, err)
	}

	// First app still responds normally after runaway termination.
	adminCall("GET", "/apps/"+app.ID+"/backend/notes", nil, 200)
}
