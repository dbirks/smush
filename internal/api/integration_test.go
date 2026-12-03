package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/auth"
	"github.com/dbirks/smush/internal/jobs"
	"github.com/dbirks/smush/internal/providers"
	"github.com/dbirks/smush/internal/store"
)

func TestWiredServicesIntegration(t *testing.T) {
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
	limited, err := s.auth.CreateToken(ctx, adminID, "limited", []string{"logs.read"}, nil, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	const app = "018f0000-0000-7000-8000-000000000001"
	now := store.FormatTime(time.Now())
	_, err = s.db.Exec(`INSERT INTO apps (id,app_key,slug,display_name,status,created_at,updated_at) VALUES (?, 'example.test', 'test', 'Test', 'active', ?, ?)`, app, now, now)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.db.Exec(`INSERT INTO signing_keys (key_id,public_key,private_ref,status,created_at) VALUES ('test-key','fake','fake','active',?)`, now)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.db.Exec(`INSERT INTO generations (id,app_id,generation,manifest_json,manifest_hash,signature,key_id,bundle_object,created_by,created_at) VALUES ('gen',?,1,?, 'fake','fake','test-key','fake','test',?)`, app, `{"requestedCapabilities":["ai.chat"],"configSchema":{"type":"object"}}`, now)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.providersReg.Upsert(ctx, providers.Provider{Alias: "fake", Kind: "llm", Driver: "fake", Model: "test"}); err != nil {
		t.Fatal(err)
	}
	s.jobRunner.Register("test", func(context.Context, *jobs.Job) (json.RawMessage, error) { return json.RawMessage(`{"ok":true}`), nil })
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
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	request := func(method, path, body, token string, cookie *http.Cookie, csrf string) (int, []byte, []*http.Cookie) {
		t.Helper()
		req, err := http.NewRequest(method, ts.URL+"/api/v1"+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if cookie != nil {
			req.AddCookie(cookie)
			req.Header.Set(auth.CSRFHeader, csrf)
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
		return resp.StatusCode, b, resp.Cookies()
	}
	status, b, cookies := request("POST", "/auth/login", `{"username":"admin","password":"fake-test-passphrase-123"}`, "", nil, "")
	if status != 200 {
		t.Fatalf("login: %d %s", status, b)
	}
	var login struct {
		CSRFToken string `json:"csrfToken"`
	}
	if err = json.Unmarshal(b, &login); err != nil {
		t.Fatal(err)
	}
	var cookie *http.Cookie
	for _, c := range cookies {
		if c.Name == auth.SessionCookie {
			cookie = c
		}
	}
	if cookie == nil {
		t.Fatal("missing session")
	}
	call := func(method, path, body string, want int) []byte {
		t.Helper()
		status, b, _ := request(method, path, body, "", cookie, login.CSRFToken)
		if status != want {
			t.Fatalf("%s %s: got %d want %d: %s", method, path, status, want, b)
		}
		return b
	}
	call("POST", "/admin/grants", fmt.Sprintf(`{"appId":%q,"capability":"ai.chat","decision":"allow","confirm":true}`, app), 201)
	b = call("GET", "/apps/"+app+"/permissions", "", 200)
	if !strings.Contains(string(b), `"capability":"ai.chat"`) {
		t.Fatalf("missing grant: %s", b)
	}
	body := `{"type":"test","idempotencyKey":"same","payload":{"value":1}}`
	var first, second struct {
		ID    string `json:"id"`
		State string `json:"state"`
	}
	if err = json.Unmarshal(call("POST", "/apps/"+app+"/jobs", body, 201), &first); err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(call("POST", "/apps/"+app+"/jobs", body, 200), &second); err != nil {
		t.Fatal(err)
	}
	if first.ID == "" || first.ID != second.ID {
		t.Fatalf("job ids differ: %q %q", first.ID, second.ID)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		b = call("GET", "/jobs/"+first.ID+"?app="+app, "", 200)
		if err = json.Unmarshal(b, &second); err != nil {
			t.Fatal(err)
		}
		if second.State == "succeeded" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("job did not complete: %s", b)
		}
		time.Sleep(20 * time.Millisecond)
	}
	call("POST", "/apps/"+app+"/backups", `{"kind":"data"}`, 201)
	call("GET", "/apps/"+app+"/backups", "", 200)
	b = call("GET", "/apps/"+app+"/generations/1/diff/1", "", 404)
	if !strings.Contains(string(b), "has no source archive") {
		t.Fatalf("diff route: %s", b)
	}
	call("POST", "/providers/fake/chat?app="+app, `{"messages":[{"role":"user","content":"hello"}]}`, 200)
	for _, group := range s.routeGroups() {
		if group.owner != "jobs" && group.owner != "permissions" && group.owner != "snapshots" {
			continue
		}
		for _, route := range group.routes {
			path := strings.ReplaceAll(route.Pattern, "{id}", app)
			path = strings.ReplaceAll(path, "{method}", "ai.chat")
			path = strings.ReplaceAll(path, "{a}", "1")
			path = strings.ReplaceAll(path, "{b}", "1")
			path = strings.ReplaceAll(path, "{gen}", "1")
			status, b, _ = request(route.Method, path, "{}", "", nil, "")
			if status != 401 {
				t.Errorf("anonymous %s %s: %d %s", route.Method, path, status, b)
			}
			if route.Scope != "" {
				status, b, _ = request(route.Method, path, "{}", limited, nil, "")
				if status != 403 {
					t.Errorf("scope %s %s: %d %s", route.Method, path, status, b)
				}
			}
		}
	}
}
