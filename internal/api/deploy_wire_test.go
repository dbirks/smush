package api

import (
	"bytes"
	"context"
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

	"github.com/dbirks/smush/internal/auth"
	"github.com/dbirks/smush/internal/build"
)

func TestDeployPreviewWire(t *testing.T) {
	ctx := context.Background()
	s, err := New(ctx, Options{Paths: testPaths(t)})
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
	if err = s.auth.SetPassword(ctx, auth.AdminUsername, "fake-test-passphrase-123"); err != nil {
		t.Fatal(err)
	}
	var adminID string
	if err = s.db.QueryRow(`SELECT id FROM administrators WHERE username='admin'`).Scan(&adminID); err != nil {
		t.Fatal(err)
	}
	token, err := s.auth.CreateToken(ctx, adminID, "test", []string{"admin"}, nil, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	for name, data := range map[string]string{"smush.toml": "schema = 1\nid = \"com.example.wire\"\nname = \"Wire\"\nentry = \"main.js\"\nentry_kind = \"script\"\ntargets = [\"watchos\"]\n", "main.js": "export default function hello() { return 'wire-js-marker'; }\n"} {
		if err = os.WriteFile(filepath.Join(dir, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	project, err := build.LoadProject(dir)
	if err != nil {
		t.Fatal(err)
	}
	bundle, err := build.Bundle(ctx, project, build.Options{Target: "watchos"})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(s.Handler())
	defer server.Close()
	call := func(method, path, contentType string, body io.Reader, want int) []byte {
		t.Helper()
		req, err := http.NewRequest(method, server.URL+"/api/v1"+path, body)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != want {
			t.Fatalf("%s %s: %d: %s", method, path, resp.StatusCode, data)
		}
		return data
	}
	var app struct {
		ID string `json:"id"`
	}
	if err = json.Unmarshal(call("POST", "/apps", "application/json", strings.NewReader(`{"appId":"com.example.wire","name":"Wire"}`), 201), &app); err != nil {
		t.Fatal(err)
	}
	if app.ID == "" {
		t.Fatal("missing app id")
	}
	var upload bytes.Buffer
	mw := multipart.NewWriter(&upload)
	if err = mw.WriteField("manifestDraft", `{"appId":"com.example.wire","runtimeRange":">=1.0.0","sdkVersion":"1.0.0","targets":["watchos"],"entryKind":"script","storageSchemaVersion":1}`); err != nil {
		t.Fatal(err)
	}
	part, err := mw.CreateFormFile("bundle", "entry.js")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = part.Write(bundle.Bundle); err != nil {
		t.Fatal(err)
	}
	if err = mw.Close(); err != nil {
		t.Fatal(err)
	}
	var generation struct {
		Generation int `json:"generation"`
	}
	if err = json.Unmarshal(call("POST", "/apps/"+app.ID+"/generations", mw.FormDataContentType(), &upload, 201), &generation); err != nil {
		t.Fatal(err)
	}
	if generation.Generation != 1 {
		t.Fatalf("generation: %+v", generation)
	}
	var list struct {
		Items []struct {
			Generation int `json:"generation"`
		} `json:"items"`
	}
	if err = json.Unmarshal(call("GET", "/apps/"+app.ID+"/generations", "", nil, 200), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Items) != 1 || list.Items[0].Generation != 1 {
		t.Fatalf("generations: %+v", list)
	}
	var session struct {
		ID string `json:"id"`
	}
	data, _ := json.Marshal(map[string]any{"appId": app.ID, "generation": 1, "profile": "watch"})
	if err = json.Unmarshal(call("POST", "/preview/sessions", "application/json", bytes.NewReader(data), 201), &session); err != nil {
		t.Fatal(err)
	}
	if session.ID == "" {
		t.Fatal("missing session id")
	}
	var result struct {
		Bundle   string          `json:"bundle"`
		Manifest json.RawMessage `json:"manifest"`
	}
	if err = json.Unmarshal(call("GET", "/preview/sessions/"+session.ID+"/bundle", "", nil, 200), &result); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(result.Bundle, "wire-js-marker") || !strings.Contains(result.Bundle, "__smushApp") || json.Valid([]byte(result.Bundle)) {
		t.Fatalf("bundle is not built JavaScript: %q", result.Bundle)
	}
	if !json.Valid(result.Manifest) {
		t.Fatalf("invalid manifest: %s", result.Manifest)
	}
}
