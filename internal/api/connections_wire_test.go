package api

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/build"
	"github.com/dbirks/smush/internal/obs"
	"github.com/go-jose/go-jose/v4"
)

func secretForms(secret string) []string {
	b := []byte(secret)
	raw := []string{
		secret,
		base64.StdEncoding.EncodeToString(b),
		base64.RawStdEncoding.EncodeToString(b),
		base64.URLEncoding.EncodeToString(b),
		base64.RawURLEncoding.EncodeToString(b),
		hex.EncodeToString(b),
		strings.ToUpper(hex.EncodeToString(b)),
		url.QueryEscape(secret),
		url.PathEscape(secret),
		strings.ToLower(url.QueryEscape(secret)),
		strings.ToLower(url.PathEscape(secret)),
	}
	if j, err := json.Marshal(secret); err == nil && len(j) >= 2 {
		raw = append(raw, string(j[1:len(j)-1]))
	}
	return raw
}

func assertNoSecretBytes(t *testing.T, label string, data []byte, forms []string) {
	t.Helper()
	text := string(data)
	for _, f := range forms {
		if f != "" && strings.Contains(text, f) {
			t.Fatalf("%s leaked secret form %q:\n%s", label, f, text)
		}
	}
}

// TestSecretNeverReachesJSOrLogsOrSnapshot verifies AC-13 end-to-end:
//   - A vault secret is configured for a connection to an echoing httptest upstream.
//   - The app (authenticated device) calls connections.request -> broker.
//   - The upstream receives the secret in the configured header.
//   - Per ADR-0010, credential-bearing response headers (Set-Cookie, Authorization, Location,
//     custom headers) are dropped, allowlisted headers (Cache-Control, ETag) are scrubbed,
//     raw and common encoded forms of the secret (base64, base64url, hex, URL-encoded,
//     JSON-escaped) are scrubbed from the response body, and truncated responses with a
//     configured secret return "[redacted]".
//   - Neither the response returned to the app, the app's log stream, server access/broker logs,
//     the audit log, nor subsequent config/data backup exports contain any secret bytes.
func TestSecretNeverReachesJSOrLogsOrSnapshot(t *testing.T) {
	const secretVal = "smush+secret/0123=4567&89abcdef"
	forms := secretForms(secretVal)

	var (
		upMu         sync.Mutex
		gotAuths     []string
		upstreamHits int
	)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upMu.Lock()
		upstreamHits++
		gotAuths = append(gotAuths, r.Header.Get("Authorization"))
		upMu.Unlock()

		// Reflect credential headers and allowlisted headers carrying secret bytes.
		w.Header().Set("Set-Cookie", "session="+secretVal)
		w.Header().Set("Authorization", "Bearer "+secretVal)
		w.Header().Set("X-Echo-Secret", secretVal)
		w.Header().Set("Cache-Control", "private, tok="+secretVal)
		w.Header().Set("ETag", `"`+hex.EncodeToString([]byte(secretVal))+`"`)

		if r.URL.Path == "/api/big" {
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte(strings.Repeat("x", 4090) + secretVal + strings.Repeat("y", 100)))
			return
		}

		w.Header().Set("Content-Type", "application/json")
		echoed := map[string]any{
			"receivedHeader": r.Header.Get("Authorization"),
			"raw":            secretVal,
			"b64":            base64.StdEncoding.EncodeToString([]byte(secretVal)),
			"rawB64":         base64.RawStdEncoding.EncodeToString([]byte(secretVal)),
			"b64url":         base64.URLEncoding.EncodeToString([]byte(secretVal)),
			"rawB64url":      base64.RawURLEncoding.EncodeToString([]byte(secretVal)),
			"hex":            hex.EncodeToString([]byte(secretVal)),
			"hexUpper":       strings.ToUpper(hex.EncodeToString([]byte(secretVal))),
			"urlQuery":       url.QueryEscape(secretVal),
			"urlPath":        url.PathEscape(secretVal),
			"ok":             true,
		}
		_ = json.NewEncoder(w).Encode(echoed)
	}))
	defer upstream.Close()

	ctx := context.Background()
	now := time.Date(2026, 2, 4, 5, 6, 7, 0, time.UTC)
	logBuf := &syncBuffer{}
	logger := obs.NewLogger(logBuf, slog.LevelInfo)

	s, err := New(ctx, Options{
		Paths: testPaths(t),
		Log:   logger,
		Now:   func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	boot, _, err := s.Bootstrap(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.auth.RedeemBootstrap(ctx, boot, "conn-wire-test"); err != nil {
		t.Fatal(err)
	}
	var adminID string
	if err := s.db.QueryRow(`SELECT id FROM administrators WHERE username='admin'`).Scan(&adminID); err != nil {
		t.Fatal(err)
	}
	adminTok, err := s.auth.CreateToken(ctx, adminID, "conn-admin", []string{"admin"}, nil, time.Hour)
	if err != nil {
		t.Fatal(err)
	}

	ts := httptest.NewServer(s.Handler())
	defer ts.Close()

	doHTTP := func(method, path string, body io.Reader, contentType string, headers map[string]string, want int) []byte {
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
		if resp.StatusCode != want {
			t.Fatalf("%s %s: status=%d want=%d body=%s", method, path, resp.StatusCode, want, b)
		}
		return b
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
		return doHTTP(method, path, r, ct, map[string]string{"Authorization": "Bearer " + adminTok}, want)
	}

	// Build a minimal app bundle requesting connections.request and declaring a secret schema field.
	projDir := t.TempDir()
	for name, content := range map[string]string{
		"smush.toml": "schema = 1\nid = \"com.example.connwire\"\nname = \"ConnWire\"\nentry = \"main.js\"\nentry_kind = \"script\"\ntargets = [\"watchos\"]\n",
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
	if err := json.Unmarshal(adminCall(http.MethodPost, "/apps", map[string]any{
		"appId": "com.example.connwire",
		"name":  "ConnWire",
	}, http.StatusCreated), &app); err != nil {
		t.Fatal(err)
	}

	var upload bytes.Buffer
	mw := multipart.NewWriter(&upload)
	draft, _ := json.Marshal(map[string]any{
		"appId":                 "com.example.connwire",
		"runtimeRange":          ">=1.0.0",
		"sdkVersion":            "1.0.0",
		"targets":               []string{"watchos"},
		"entryKind":             "script",
		"requestedCapabilities": []string{"connections.request"},
		"storageSchemaVersion":  1,
		"configSchema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"apiKey": map[string]any{
					"type":           "string",
					"x-smush-secret": "vault",
				},
			},
		},
	})
	if err := mw.WriteField("manifestDraft", string(draft)); err != nil {
		t.Fatal(err)
	}
	part, err := mw.CreateFormFile("bundle", "entry.js")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(bundleRes.Bundle); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	doHTTP(http.MethodPost, "/apps/"+app.ID+"/generations", &upload, mw.FormDataContentType(),
		map[string]string{"Authorization": "Bearer " + adminTok}, http.StatusCreated)

	// Enroll a DPoP device, deploy generation 1, ack healthy, and grant connections.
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
			"jti": fmt.Sprintf("conn-jti-%d", jtiSeq),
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

	enrollBody, _ := json.Marshal(map[string]any{
		"publicJwk":      jose.JSONWebKey{Key: &devKey.PublicKey},
		"label":          "watch-conn",
		"platform":       "watchos",
		"runtimeVersion": "1.0.0",
		"nonce":          "conn-nonce",
	})
	var enrollOut struct {
		DeviceCode string `json:"deviceCode"`
		UserPhrase string `json:"userPhrase"`
	}
	if err := json.Unmarshal(doHTTP(http.MethodPost, "/enrollments", bytes.NewReader(enrollBody), "application/json", nil, http.StatusCreated), &enrollOut); err != nil {
		t.Fatal(err)
	}
	adminCall(http.MethodPost, "/admin/enrollments/approve-phrase", map[string]any{"phrase": enrollOut.UserPhrase}, http.StatusOK)

	pollBody, _ := json.Marshal(map[string]any{"deviceCode": enrollOut.DeviceCode})
	var devTokens struct {
		DeviceID    string `json:"deviceId"`
		AccessToken string `json:"accessToken"`
	}
	pollResp := doHTTP(http.MethodPost, "/enrollments/poll", bytes.NewReader(pollBody), "application/json",
		map[string]string{"DPoP": makeProof(http.MethodPost, "/enrollments/poll", "")}, http.StatusOK)
	if err := json.Unmarshal(pollResp, &devTokens); err != nil {
		t.Fatal(err)
	}

	deviceCall := func(method, path string, body any, idempKey string, want int) []byte {
		t.Helper()
		var r io.Reader
		ct := ""
		if body != nil {
			b, _ := json.Marshal(body)
			r = bytes.NewReader(b)
			ct = "application/json"
		}
		hdrs := map[string]string{
			"Authorization": "DPoP " + devTokens.AccessToken,
			"DPoP":          makeProof(method, path, devTokens.AccessToken),
		}
		if idempKey != "" {
			hdrs["Idempotency-Key"] = idempKey
		}
		return doHTTP(method, path, r, ct, hdrs, want)
	}

	var dep struct {
		Sequence int64 `json:"sequence"`
	}
	if err := json.Unmarshal(adminCall(http.MethodPost, "/apps/"+app.ID+"/deployments", map[string]any{
		"deviceId":   devTokens.DeviceID,
		"generation": 1,
	}, http.StatusCreated), &dep); err != nil {
		t.Fatal(err)
	}
	for _, st := range []string{"downloading", "activating", "healthy"} {
		payload := map[string]any{"appUuid": app.ID, "sequence": dep.Sequence, "status": st}
		if st == "healthy" {
			payload["observedGeneration"] = 1
		}
		deviceCall(http.MethodPost, "/device/ack", payload, "", http.StatusOK)
	}

	adminCall(http.MethodPost, "/admin/grants", map[string]any{
		"appId":      app.ID,
		"capability": "connections",
		"decision":   "allow",
		"confirm":    true,
	}, http.StatusCreated)

	// Store vault secret, bind alias in app config, and register the connection.
	adminCall(http.MethodPost, "/admin/secrets", map[string]any{
		"name":  "upstream.token",
		"value": secretVal,
	}, http.StatusCreated)
	secretsList := adminCall(http.MethodGet, "/admin/secrets", nil, http.StatusOK)
	assertNoSecretBytes(t, "GET /admin/secrets", secretsList, forms)

	adminCall(http.MethodPost, "/apps/"+app.ID+"/config", map[string]any{
		"values": map[string]any{"apiKey": "upstream.token"},
	}, http.StatusOK)
	cfgView := adminCall(http.MethodGet, "/apps/"+app.ID+"/config", nil, http.StatusOK)
	assertNoSecretBytes(t, "GET /apps/{id}/config", cfgView, forms)

	adminCall(http.MethodPost, "/admin/connections", map[string]any{
		"alias":        "echo-svc",
		"origin":       upstream.URL,
		"pathPrefixes": []string{"/api"},
		"methods":      []string{"GET", "POST"},
		"secretName":   "upstream.token",
		"inject": map[string]any{
			"header": "Authorization",
			"format": "Bearer {secret}",
		},
		"allowPrivate": true,
		"allowedCidrs": []string{"127.0.0.0/8"},
		"maxBytes":     4096,
		"timeoutMs":    5000,
		"appIds":       []string{app.ID},
	}, http.StatusOK)

	// SafeAlias listing for the device contains no secret or origin.
	safeAliases := deviceCall(http.MethodGet, "/apps/"+app.ID+"/connections", nil, "", http.StatusOK)
	assertNoSecretBytes(t, "GET /apps/{id}/connections", safeAliases, forms)
	if strings.Contains(string(safeAliases), upstream.URL) || strings.Contains(string(safeAliases), "upstream.token") {
		t.Fatalf("SafeAlias leaked origin or secretName: %s", safeAliases)
	}

	// 1. App -> connections.request -> broker against /api/echo (full JSON echo reflection).
	echoRespBytes := deviceCall(http.MethodPost, "/apps/"+app.ID+"/connections/echo-svc/request", map[string]any{
		"method": "POST",
		"path":   "/api/echo",
		"body":   map[string]any{"ping": 1},
	}, "idem-conn-echo-1", http.StatusOK)

	assertNoSecretBytes(t, "connections.request echo response", echoRespBytes, forms)

	var echoResp struct {
		Status    int               `json:"status"`
		Headers   map[string]string `json:"headers"`
		Body      json.RawMessage   `json:"body"`
		Truncated bool              `json:"truncated"`
	}
	if err := json.Unmarshal(echoRespBytes, &echoResp); err != nil {
		t.Fatalf("unmarshal broker echo response: %v (%s)", err, echoRespBytes)
	}
	if echoResp.Status != http.StatusOK || echoResp.Truncated {
		t.Fatalf("unexpected broker echo response: %+v", echoResp)
	}
	for _, dropped := range []string{"Set-Cookie", "Authorization", "Location", "X-Echo-Secret"} {
		if _, exists := echoResp.Headers[dropped]; exists {
			t.Fatalf("credential/disallowed response header %q was not dropped: %+v", dropped, echoResp.Headers)
		}
	}
	if !strings.Contains(echoResp.Headers["Cache-Control"], "[redacted]") || !strings.Contains(echoResp.Headers["Etag"], "[redacted]") {
		t.Fatalf("expected allowlisted headers to be scrubbed per ADR-0010, got: %+v", echoResp.Headers)
	}

	// 2. Truncated upstream response carrying a secret must return "[redacted]" bodyText (ADR-0010).
	bigRespBytes := deviceCall(http.MethodPost, "/apps/"+app.ID+"/connections/echo-svc/request", map[string]any{
		"method": "GET",
		"path":   "/api/big",
	}, "idem-conn-big-1", http.StatusOK)
	assertNoSecretBytes(t, "connections.request truncated response", bigRespBytes, forms)
	var bigResp struct {
		BodyText  string `json:"bodyText"`
		Truncated bool   `json:"truncated"`
	}
	if err := json.Unmarshal(bigRespBytes, &bigResp); err != nil {
		t.Fatal(err)
	}
	if !bigResp.Truncated || bigResp.BodyText != "[redacted]" {
		t.Fatalf("expected truncated redacted response, got: %+v", bigResp)
	}

	// Verify the upstream actually received the injected vault secret on both requests.
	upMu.Lock()
	hits := upstreamHits
	auths := append([]string(nil), gotAuths...)
	upMu.Unlock()
	if hits != 2 {
		t.Fatalf("upstream hits = %d, want 2", hits)
	}
	for i, got := range auths {
		if got != "Bearer "+secretVal {
			t.Fatalf("upstream request %d Authorization = %q, want %q", i, got, "Bearer "+secretVal)
		}
	}

	// 3. App's log stream and server slog output contain no secret bytes.
	deviceCall(http.MethodPost, "/device/logs", map[string]any{
		"appUuid": app.ID,
		"entries": []map[string]any{
			{"level": "info", "message": "broker reply: " + string(echoRespBytes)},
		},
	}, "", http.StatusOK)

	appLogs := adminCall(http.MethodGet, "/admin/logs?app="+app.ID, nil, http.StatusOK)
	assertNoSecretBytes(t, "GET /admin/logs", appLogs, forms)
	if !strings.Contains(string(appLogs), "broker reply:") {
		t.Fatalf("expected uploaded app log entry in /admin/logs: %s", appLogs)
	}
	assertNoSecretBytes(t, "server slog buffer", []byte(logBuf.String()), forms)

	// 4. Audit log contains no secret bytes.
	auditBytes := adminCall(http.MethodGet, "/admin/audit", nil, http.StatusOK)
	assertNoSecretBytes(t, "GET /admin/audit", auditBytes, forms)
	if !strings.Contains(string(auditBytes), `"items":[`) {
		t.Fatalf("unexpected audit response: %s", auditBytes)
	}

	// 5. Subsequent config export and plaintext data backup contain no secret bytes.
	var cfgSnap struct {
		ID         string `json:"id"`
		ObjectHash string `json:"objectHash"`
	}
	if err := json.Unmarshal(adminCall(http.MethodPost, "/apps/"+app.ID+"/backups", map[string]any{
		"kind": "config",
	}, http.StatusCreated), &cfgSnap); err != nil {
		t.Fatal(err)
	}
	cfgExportBytes := adminCall(http.MethodGet, "/backups/"+cfgSnap.ID+"/config", nil, http.StatusOK)
	assertNoSecretBytes(t, "GET /backups/{id}/config", cfgExportBytes, forms)
	cfgObjBytes, err := s.objects.ReadAll(ctx, cfgSnap.ObjectHash, 0)
	if err != nil {
		t.Fatal(err)
	}
	assertNoSecretBytes(t, "config backup object bytes", cfgObjBytes, forms)

	var dataSnap struct {
		ID         string `json:"id"`
		ObjectHash string `json:"objectHash"`
	}
	if err := json.Unmarshal(adminCall(http.MethodPost, "/apps/"+app.ID+"/backups", map[string]any{
		"kind":      "data",
		"plaintext": true,
	}, http.StatusCreated), &dataSnap); err != nil {
		t.Fatal(err)
	}
	dataObjBytes, err := s.objects.ReadAll(ctx, dataSnap.ObjectHash, 0)
	if err != nil {
		t.Fatal(err)
	}
	assertNoSecretBytes(t, "data backup object bytes", dataObjBytes, forms)
}
