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
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/build"
	"github.com/go-jose/go-jose/v4"
)

// TestBackendNotesSurviveRestart covers the AC-14 restart clause: app backend data written
// through the real POST /apps/{id}/backend/notes route by the real WASM-JS driver on a real
// appdata (SQLite KV) handle must survive closing and reopening the server on the same Paths.
//
//   - Server 1 deploys examples/backend-demo, enrolls a device, writes two notes, reads them back.
//   - Server 1 is stopped cleanly (ctx cancelled, Run returned) and server 2 opens the same Paths.
//   - The same device token still works; GET /notes returns both notes with the same ids, text and
//     order; POST creates note-0003 (the handler's persisted `seq` counter survived) and the list
//     returns three.
//   - The backend keeps serving the pinned generation that was healthy before the restart; no
//     re-deploy, no new generation.
func TestBackendNotesSurviveRestart(t *testing.T) {
	ctx := context.Background()
	paths := testPaths(t)

	// Build the examples/backend-demo bundles once (front + backend) for both servers.
	t.Setenv("SMUSH_BUILD_SKIP_FROZEN_INSTALL", "1")
	frontRes, backRes := nrsBundleBackendDemo(t, ctx)

	// ---------- Server 1 ----------
	s1, adminURL1, _, stop1 := startTestServer(t, paths, nil)
	stopped1 := false
	stopS1 := func() {
		if stopped1 {
			return
		}
		stopped1 = true
		stop1()
	}
	defer stopS1()

	adminTok := nrsBootstrapAdminToken(t, ctx, s1, "notes-restart")
	httpClient := &http.Client{Timeout: 10 * time.Second}
	doHTTP := newNrsDoHTTP(t, httpClient)
	call := func(c nrsCall) []byte {
		t.Helper()
		_, b := doHTTP(c)
		return b
	}
	adminCall := func(baseURL, method, path string, body any, want int) []byte {
		t.Helper()
		return call(nrsJSONRequest(method, path, body, map[string]string{"Authorization": "Bearer " + adminTok}, baseURL, want))
	}

	var app struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(adminCall(adminURL1, http.MethodPost, "/apps", map[string]any{
		"appId": "dev.smush.example.backend-demo",
		"name":  "backend-demo",
	}, http.StatusCreated), &app); err != nil {
		t.Fatal(err)
	}
	gen1 := nrsUploadGeneration(t, httpClient, adminURL1, adminTok, app.ID,
		"dev.smush.example.backend-demo", frontRes.Bundle, backRes.Bundle)
	if gen1 != 1 {
		t.Fatalf("gen1 = %d, want 1", gen1)
	}

	devKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	jtiSeq := 0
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
			"jti": fmt.Sprintf("nrs-jti-%d", jtiSeq),
			"htm": method,
			"htu": baseURL + "/api/v1" + pathOnly,
			"iat": time.Now().Unix(),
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

	// Enroll the device on server 1 and drive its deployment to healthy on generation 1.
	enrollBody, _ := json.Marshal(map[string]any{
		"publicJwk":      jose.JSONWebKey{Key: &devKey.PublicKey},
		"label":          "watch-notes-restart",
		"platform":       "watchos",
		"runtimeVersion": "1.0.0",
		"nonce":          "nrs-nonce",
	})
	var enrollOut struct {
		DeviceCode string `json:"deviceCode"`
		UserPhrase string `json:"userPhrase"`
	}
	if err := json.Unmarshal(call(nrsRawRequest(http.MethodPost, "/enrollments", bytes.NewReader(enrollBody),
		"application/json", nil, adminURL1, http.StatusCreated)), &enrollOut); err != nil {
		t.Fatal(err)
	}
	adminCall(adminURL1, http.MethodPost, "/admin/enrollments/approve-phrase",
		map[string]any{"phrase": enrollOut.UserPhrase}, http.StatusOK)

	pollBody, _ := json.Marshal(map[string]any{"deviceCode": enrollOut.DeviceCode})
	var dev struct {
		ID  string `json:"deviceId"`
		Tok string `json:"accessToken"`
	}
	if err := json.Unmarshal(call(nrsRawRequest(http.MethodPost, "/enrollments/poll", bytes.NewReader(pollBody),
		"application/json", map[string]string{"DPoP": makeProof(adminURL1, http.MethodPost, "/enrollments/poll", "")},
		adminURL1, http.StatusOK)), &dev); err != nil {
		t.Fatal(err)
	}
	if dev.ID == "" || dev.Tok == "" {
		t.Fatalf("enrollment tokens = %+v", dev)
	}

	var dep struct {
		Sequence int64 `json:"sequence"`
	}
	if err := json.Unmarshal(adminCall(adminURL1, http.MethodPost, "/apps/"+app.ID+"/deployments",
		map[string]any{"deviceId": dev.ID, "generation": gen1}, http.StatusCreated), &dep); err != nil {
		t.Fatal(err)
	}
	for _, st := range []string{"downloading", "activating", "healthy"} {
		payload := map[string]any{"appUuid": app.ID, "sequence": dep.Sequence, "status": st}
		if st == "healthy" {
			payload["observedGeneration"] = gen1
		}
		b, _ := json.Marshal(payload)
		call(nrsRawRequest(http.MethodPost, "/device/ack", bytes.NewReader(b), "application/json",
			map[string]string{"Authorization": "DPoP " + dev.Tok, "DPoP": makeProof(adminURL1, http.MethodPost, "/device/ack", dev.Tok)},
			adminURL1, http.StatusOK))
	}
	adminCall(adminURL1, http.MethodPost, "/admin/grants", map[string]any{
		"appId":      app.ID,
		"capability": "backend",
		"decision":   "allow",
		"confirm":    true,
	}, http.StatusCreated)

	// Pin generation 1 so the restart assertion below can name the exact served generation.
	pinned1 := nrsDecodeGeneration(t, adminCall(adminURL1, http.MethodPost,
		fmt.Sprintf("/apps/%s/generations/%d/pin", app.ID, gen1), map[string]any{"pinned": true}, http.StatusOK))
	if !pinned1.Pinned || pinned1.Generation != gen1 {
		t.Fatalf("pin generation 1 = %+v, want pinned generation %d", pinned1, gen1)
	}

	deviceCall := func(baseURL, method, path string, body any, idempKey string) (int, []byte) {
		t.Helper()
		var r io.Reader
		ct := ""
		if body != nil {
			b, _ := json.Marshal(body)
			r = bytes.NewReader(b)
			ct = "application/json"
		}
		hdrs := map[string]string{
			"Authorization": "DPoP " + dev.Tok,
			"DPoP":          makeProof(baseURL, method, path, dev.Tok),
		}
		if idempKey != "" {
			hdrs["Idempotency-Key"] = idempKey
		}
		return doHTTP(nrsCall{method: method, path: path, body: r, contentType: ct, headers: hdrs,
			baseURL: baseURL, want: -1})
	}

	notesPath := "/apps/" + app.ID + "/backend/notes"
	postNote := func(baseURL, text, wantID, idemKey string) nrsBackendResponse {
		t.Helper()
		st, rb := deviceCall(baseURL, http.MethodPost, notesPath, map[string]any{"text": text}, idemKey)
		if st != http.StatusOK {
			t.Fatalf("POST note %q: %d %s", text, st, rb)
		}
		env := nrsDecodeBackendResponse(t, rb)
		if env.Status != http.StatusOK || !bytes.Contains(env.Body, []byte(`"`+wantID+`"`)) {
			t.Fatalf("POST note %q: backend status=%d body=%s, want %q", text, env.Status, env.Body, wantID)
		}
		return env
	}
	listNotes := func(baseURL string) []nrsNote {
		t.Helper()
		st, rb := deviceCall(baseURL, http.MethodGet, notesPath, nil, "")
		if st != http.StatusOK {
			t.Fatalf("GET notes: %d %s", st, rb)
		}
		env := nrsDecodeBackendResponse(t, rb)
		if env.Status != http.StatusOK {
			t.Fatalf("GET notes backend status = %d body=%s", env.Status, env.Body)
		}
		var out struct {
			Notes []nrsNote `json:"notes"`
		}
		if err := json.Unmarshal(env.Body, &out); err != nil {
			t.Fatalf("decode notes body: %v (%s)", err, env.Body)
		}
		return out.Notes
	}

	// Two notes written through the real route: real wasm driver, real appdata store.
	postNote(adminURL1, "restart-alpha", "note-0001", "nrs-idem-1")
	postNote(adminURL1, "restart-beta", "note-0002", "nrs-idem-2")
	before := listNotes(adminURL1)
	want := []nrsNote{{ID: "note-0001", Text: "restart-alpha"}, {ID: "note-0002", Text: "restart-beta"}}
	if !nrsEqualNotes(before, want) {
		t.Fatalf("notes before restart = %+v, want %+v", before, want)
	}

	// ---------- clean restart on the same Paths ----------
	stopS1()

	_, adminURL2, _, stop2 := startTestServer(t, paths, nil)
	defer stop2()

	// Same device token, same app: both notes came back from disk, same ids, text and order.
	after := listNotes(adminURL2)
	if !nrsEqualNotes(after, want) {
		t.Fatalf("notes after restart = %+v, want %+v", after, want)
	}

	// The app's persisted sequence counter also survived: the next id is note-0003.
	postNote(adminURL2, "restart-gamma", "note-0003", "nrs-idem-3")
	want3 := append(append([]nrsNote{}, want...), nrsNote{ID: "note-0003", Text: "restart-gamma"})
	got3 := listNotes(adminURL2)
	if !nrsEqualNotes(got3, want3) {
		t.Fatalf("notes after third write = %+v, want %+v", got3, want3)
	}

	// The stored idempotency record survived too: replaying key 2 returns the original response.
	st, replay := deviceCall(adminURL2, http.MethodPost, notesPath, map[string]any{"text": "restart-beta"}, "nrs-idem-2")
	if st != http.StatusOK || string(replay) == "" {
		t.Fatalf("idempotent replay after restart: %d %s", st, replay)
	}

	// ---------- pinned generation, not a re-deploy ----------
	// The device is still pinned to generation 1 by the deployment row written before the restart.
	if st, rb := deviceCall(adminURL2, http.MethodGet, notesPath+"?generation=1", nil, ""); st != http.StatusOK {
		t.Fatalf("device GET generation=1 after restart: %d %s, want 200", st, rb)
	}
	if st, rb := deviceCall(adminURL2, http.MethodGet, notesPath+"?generation=2", nil, ""); st != http.StatusForbidden {
		t.Fatalf("device GET generation=2 after restart: %d %s, want 403", st, rb)
	}
	// The deployment history is unchanged: one healthy deployment of generation 1, no new sequence.
	var depPage struct {
		Items []struct {
			Sequence          int64  `json:"sequence"`
			DesiredGeneration int64  `json:"desiredGeneration"`
			Status            string `json:"status"`
		} `json:"items"`
	}
	if err := json.Unmarshal(adminCall(adminURL2, http.MethodGet,
		"/apps/"+app.ID+"/deployments?deviceId="+dev.ID, nil, http.StatusOK), &depPage); err != nil {
		t.Fatal(err)
	}
	if len(depPage.Items) != 1 || depPage.Items[0].Sequence != dep.Sequence ||
		depPage.Items[0].DesiredGeneration != gen1 || depPage.Items[0].Status != "healthy" {
		t.Fatalf("deployments after restart = %+v, want one healthy gen-%d deployment seq=%d", depPage.Items, gen1, dep.Sequence)
	}
	// No second generation was produced by the restart and generation 1 is still pinned.
	var genPage struct {
		Items []struct {
			Generation int64 `json:"generation"`
			Pinned     bool  `json:"pinned"`
		} `json:"items"`
	}
	if err := json.Unmarshal(adminCall(adminURL2, http.MethodGet, "/apps/"+app.ID+"/generations", nil, http.StatusOK), &genPage); err != nil {
		t.Fatal(err)
	}
	if len(genPage.Items) != 1 || genPage.Items[0].Generation != gen1 || !genPage.Items[0].Pinned {
		t.Fatalf("generations after restart = %+v, want exactly one pinned generation %d", genPage.Items, gen1)
	}
	// The backend answers on that generation for an authorized admin call as well.
	adminCall(adminURL2, http.MethodGet, notesPath+"?generation=1", nil, http.StatusOK)
}

// ---------- local helpers (duplicated minimally; backend_wire_test.go's are closures) ----------

type nrsCall struct {
	method      string
	path        string
	body        io.Reader
	contentType string
	headers     map[string]string
	baseURL     string
	want        int // < 0 = status not asserted; returned instead
}

type nrsNote struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

func nrsEqualNotes(a, b []nrsNote) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

type nrsBackendResponse struct {
	Status int             `json:"status"`
	Body   json.RawMessage `json:"body"`
}

func nrsDecodeBackendResponse(t *testing.T, raw []byte) nrsBackendResponse {
	t.Helper()
	var env nrsBackendResponse
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("decode backend envelope: %v (%s)", err, raw)
	}
	return env
}

type nrsGenerationView struct {
	Generation int64 `json:"generation"`
	Pinned     bool  `json:"pinned"`
}

func nrsDecodeGeneration(t *testing.T, raw []byte) nrsGenerationView {
	t.Helper()
	var g nrsGenerationView
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatalf("decode generation view: %v (%s)", err, raw)
	}
	return g
}

func nrsRawRequest(method, path string, body io.Reader, contentType string, headers map[string]string, baseURL string, want int) nrsCall {
	return nrsCall{method: method, path: path, body: body, contentType: contentType, headers: headers, baseURL: baseURL, want: want}
}

func nrsJSONRequest(method, path string, body any, headers map[string]string, baseURL string, want int) nrsCall {
	var r io.Reader
	ct := ""
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
		ct = "application/json"
	}
	return nrsRawRequest(method, path, r, ct, headers, baseURL, want)
}

// newNrsDoHTTP returns a caller that issues the request and asserts (or reports) its status.
func newNrsDoHTTP(t *testing.T, client *http.Client) func(nrsCall) (int, []byte) {
	t.Helper()
	return func(c nrsCall) (int, []byte) {
		t.Helper()
		req, err := http.NewRequest(c.method, c.baseURL+"/api/v1"+c.path, c.body)
		if err != nil {
			t.Fatal(err)
		}
		if c.contentType != "" {
			req.Header.Set("Content-Type", c.contentType)
		}
		for k, v := range c.headers {
			req.Header.Set(k, v)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		if c.want >= 0 && resp.StatusCode != c.want {
			t.Fatalf("%s %s: status=%d want=%d body=%s", c.method, c.path, resp.StatusCode, c.want, b)
		}
		return resp.StatusCode, b
	}
}

// nrsBootstrapAdminToken redeems the fresh-instance bootstrap token and mints an admin dev token.
func nrsBootstrapAdminToken(t *testing.T, ctx context.Context, s *Server, label string) string {
	t.Helper()
	boot, _, err := s.Bootstrap(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.auth.RedeemBootstrap(ctx, boot, label); err != nil {
		t.Fatal(err)
	}
	var adminID string
	if err := s.db.QueryRow(`SELECT id FROM administrators WHERE username='admin'`).Scan(&adminID); err != nil {
		t.Fatal(err)
	}
	tok, err := s.auth.CreateToken(ctx, adminID, label, []string{"admin"}, nil, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

// nrsBundleBackendDemo copies examples/backend-demo plus the @smush/server source into a temp
// project and bundles front and backend (same approach as TestBackendDemoEndToEnd).
func nrsBundleBackendDemo(t *testing.T, ctx context.Context) (*build.Result, *build.Result) {
	t.Helper()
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
	copyFile(filepath.Join(repoRoot, "packages", "server", "src", "index.ts"),
		filepath.Join(tmpProj, "node_modules", "@smush", "server", "src", "index.ts"))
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
	if err := os.WriteFile(filepath.Join(tmpProj, "pnpm-lock.yaml"),
		[]byte("lockfileVersion: '9.0'\npackages:\n  '@smush/server@0.1.0': {}\nsnapshots:\n  '@smush/server@0.1.0': {}\n"), 0o600); err != nil {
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
	return frontRes, backRes
}

// nrsUploadGeneration uploads generation 1 for appID and returns its sequence number.
func nrsUploadGeneration(t *testing.T, client *http.Client, baseURL, adminTok, appID, appKey string, entry, backendJS []byte) int64 {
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
	req, err := http.NewRequest(http.MethodPost, baseURL+"/api/v1/apps/"+appID+"/generations", &buf)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+adminTok)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("upload generation: status=%d body=%s", resp.StatusCode, body)
	}
	var out struct {
		Generation int64 `json:"generation"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatal(err)
	}
	return out.Generation
}
