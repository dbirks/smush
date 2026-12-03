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
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/build"
	"github.com/go-jose/go-jose/v4"
)

// TestRestartPreservesAppsAndEnrolledDevices verifies AC-01 persistence across server restart:
// an app, its uploaded generation, an enrolled device, and a deployment survive closing and
// reopening the server on the same data paths, and GET /api/v1/apps, GET /api/v1/devices/{id},
// and GET /api/v1/device/sync return the same rows.
func TestRestartPreservesAppsAndEnrolledDevices(t *testing.T) {
	ctx := context.Background()
	paths := testPaths(t)
	now := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)

	s1, err := New(ctx, Options{Paths: paths, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	boot, _, err := s1.Bootstrap(ctx)
	if err != nil {
		_ = s1.Close()
		t.Fatal(err)
	}
	if _, err := s1.auth.RedeemBootstrap(ctx, boot, "restart-test"); err != nil {
		_ = s1.Close()
		t.Fatal(err)
	}
	var adminID string
	if err := s1.db.QueryRow(`SELECT id FROM administrators WHERE username='admin'`).Scan(&adminID); err != nil {
		_ = s1.Close()
		t.Fatal(err)
	}
	adminTok, err := s1.auth.CreateToken(ctx, adminID, "admin-restart", []string{"admin"}, nil, time.Hour)
	if err != nil {
		_ = s1.Close()
		t.Fatal(err)
	}

	ts1 := httptest.NewServer(s1.Handler())
	closedFirst := false
	defer func() {
		if !closedFirst {
			ts1.Close()
			_ = s1.Close()
		}
	}()

	doReq := func(baseURL string, client *http.Client, method, path string, body io.Reader, contentType string, headers map[string]string, want int) []byte {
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
		resp, err := client.Do(req)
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

	// Build a minimal bundle for generation 1.
	projDir := t.TempDir()
	files := map[string]string{
		"smush.toml": "schema = 1\nid = \"com.example.restart\"\nname = \"RestartApp\"\nentry = \"main.js\"\nentry_kind = \"script\"\ntargets = [\"watchos\"]\n",
		"main.js":    "export default function main() { return 'restart-marker'; }\n",
	}
	for name, content := range files {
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

	// Register app and upload generation 1.
	adminHdrs := map[string]string{"Authorization": "Bearer " + adminTok}
	var app struct {
		ID    string `json:"id"`
		AppID string `json:"appId"`
		Name  string `json:"name"`
	}
	rawApp := doReq(ts1.URL, ts1.Client(), http.MethodPost, "/apps",
		strings.NewReader(`{"appId":"com.example.restart","name":"RestartApp"}`),
		"application/json", adminHdrs, http.StatusCreated)
	if err := json.Unmarshal(rawApp, &app); err != nil {
		t.Fatal(err)
	}

	var upload bytes.Buffer
	mw := multipart.NewWriter(&upload)
	if err := mw.WriteField("manifestDraft", `{"appId":"com.example.restart","runtimeRange":">=1.0.0","sdkVersion":"1.0.0","targets":["watchos"],"entryKind":"script","storageSchemaVersion":1}`); err != nil {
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
	doReq(ts1.URL, ts1.Client(), http.MethodPost, "/apps/"+app.ID+"/generations",
		&upload, mw.FormDataContentType(), adminHdrs, http.StatusCreated)

	// Enroll a DPoP device using the pairing flow.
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
		claims := map[string]any{
			"jti": fmt.Sprintf("restart-jti-%d", jtiSeq),
			"htm": method,
			"htu": baseURL + "/api/v1" + path,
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
		"label":          "watch-restart",
		"platform":       "watchos",
		"runtimeVersion": "1.0.0",
		"nonce":          "restart-nonce",
	})
	var enrollOut struct {
		DeviceCode string `json:"deviceCode"`
		UserPhrase string `json:"userPhrase"`
	}
	rawEnroll := doReq(ts1.URL, ts1.Client(), http.MethodPost, "/enrollments",
		bytes.NewReader(enrollBody), "application/json", nil, http.StatusCreated)
	if err := json.Unmarshal(rawEnroll, &enrollOut); err != nil {
		t.Fatal(err)
	}
	approveBody, _ := json.Marshal(map[string]any{"phrase": enrollOut.UserPhrase})
	doReq(ts1.URL, ts1.Client(), http.MethodPost, "/admin/enrollments/approve-phrase",
		bytes.NewReader(approveBody), "application/json", adminHdrs, http.StatusOK)

	pollBody, _ := json.Marshal(map[string]any{"deviceCode": enrollOut.DeviceCode})
	var devTokens struct {
		DeviceID    string `json:"deviceId"`
		AccessToken string `json:"accessToken"`
	}
	rawPoll := doReq(ts1.URL, ts1.Client(), http.MethodPost, "/enrollments/poll",
		bytes.NewReader(pollBody), "application/json",
		map[string]string{"DPoP": makeProof(ts1.URL, http.MethodPost, "/enrollments/poll", "")},
		http.StatusOK)
	if err := json.Unmarshal(rawPoll, &devTokens); err != nil {
		t.Fatal(err)
	}

	// Stage a deployment so /device/sync carries the app + generation row.
	depBody, _ := json.Marshal(map[string]any{"deviceId": devTokens.DeviceID, "generation": 1})
	doReq(ts1.URL, ts1.Client(), http.MethodPost, "/apps/"+app.ID+"/deployments",
		bytes.NewReader(depBody), "application/json", adminHdrs, http.StatusCreated)

	type appsPage struct {
		Items []struct {
			ID     string `json:"id"`
			AppID  string `json:"appId"`
			Name   string `json:"name"`
			Status string `json:"status"`
		} `json:"items"`
	}
	type deviceRow struct {
		ID            string `json:"id"`
		Label         string `json:"label"`
		Platform      string `json:"platform"`
		JWKThumbprint string `json:"jwkThumbprint"`
		Status        string `json:"status"`
	}
	type syncResp struct {
		ServerID string `json:"serverId"`
		Apps     []struct {
			AppUUID    string `json:"appUuid"`
			AppID      string `json:"appId"`
			Name       string `json:"name"`
			Deployment struct {
				Sequence          int64 `json:"sequence"`
				DesiredGeneration int64 `json:"desiredGeneration"`
			} `json:"deployment"`
			Release struct {
				ManifestHash string `json:"manifestHash"`
				Signature    string `json:"signature"`
				KeyID        string `json:"keyId"`
			} `json:"release"`
		} `json:"apps"`
	}

	fetchSnapshot := func(baseURL string, client *http.Client) (appsPage, deviceRow, syncResp) {
		t.Helper()
		var appsBefore appsPage
		if err := json.Unmarshal(doReq(baseURL, client, http.MethodGet, "/apps", nil, "", adminHdrs, http.StatusOK), &appsBefore); err != nil {
			t.Fatal(err)
		}
		var devBefore deviceRow
		if err := json.Unmarshal(doReq(baseURL, client, http.MethodGet, "/devices/"+devTokens.DeviceID, nil, "", adminHdrs, http.StatusOK), &devBefore); err != nil {
			t.Fatal(err)
		}
		var syncBefore syncResp
		devHdrs := map[string]string{
			"Authorization": "DPoP " + devTokens.AccessToken,
			"DPoP":          makeProof(baseURL, http.MethodGet, "/device/sync", devTokens.AccessToken),
		}
		if err := json.Unmarshal(doReq(baseURL, client, http.MethodGet, "/device/sync", nil, "", devHdrs, http.StatusOK), &syncBefore); err != nil {
			t.Fatal(err)
		}
		return appsBefore, devBefore, syncBefore
	}

	appsBefore, devBefore, syncBefore := fetchSnapshot(ts1.URL, ts1.Client())
	if len(appsBefore.Items) != 1 || appsBefore.Items[0].ID != app.ID {
		t.Fatalf("apps before restart = %+v", appsBefore.Items)
	}
	if devBefore.ID != devTokens.DeviceID || devBefore.Label != "watch-restart" || devBefore.Status != "active" {
		t.Fatalf("device before restart = %+v", devBefore)
	}
	if len(syncBefore.Apps) != 1 || syncBefore.Apps[0].AppUUID != app.ID || syncBefore.Apps[0].Deployment.DesiredGeneration != 1 {
		t.Fatalf("sync before restart = %+v", syncBefore)
	}

	// Close first server cleanly, then reopen on the exact same Paths.
	ts1.Close()
	if err := s1.Close(); err != nil {
		t.Fatalf("close server 1: %v", err)
	}
	closedFirst = true

	s2, err := New(ctx, Options{Paths: paths, Now: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("reopen server: %v", err)
	}
	defer s2.Close()
	ts2 := httptest.NewServer(s2.Handler())
	defer ts2.Close()

	appsAfter, devAfter, syncAfter := fetchSnapshot(ts2.URL, ts2.Client())
	if !reflect.DeepEqual(appsAfter, appsBefore) {
		t.Fatalf("apps mismatch across restart:\nbefore: %+v\nafter:  %+v", appsBefore, appsAfter)
	}
	if !reflect.DeepEqual(devAfter, devBefore) {
		t.Fatalf("device mismatch across restart:\nbefore: %+v\nafter:  %+v", devBefore, devAfter)
	}
	if !reflect.DeepEqual(syncAfter, syncBefore) {
		t.Fatalf("device/sync mismatch across restart:\nbefore: %+v\nafter:  %+v", syncBefore, syncAfter)
	}
}
