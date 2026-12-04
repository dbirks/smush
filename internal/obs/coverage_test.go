package obs

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/testutil"
)

func TestAllRedactionPatterns(t *testing.T) {
	for _, k := range []string{"token", "secret", "password", "authorization", "cookie", "dpop", "key", "prompt", "audio"} {
		t.Run(k, func(t *testing.T) {
			var b bytes.Buffer
			l := NewLogger(&b, slog.LevelInfo)
			l.With("prefix_"+strings.ToUpper(k), "fake-sensitive").Info("message", "nested", map[string]any{k: "fake-nested"})
			if strings.Contains(b.String(), "fake-sensitive") || strings.Contains(b.String(), "fake-nested") {
				t.Fatal(b.String())
			}
		})
	}
	for _, v := range []string{"smush_adm_fakefakefakefakefake", "Bearer fakecredential", "DPoP fakecredential"} {
		var b bytes.Buffer
		NewLogger(&b, slog.LevelInfo).Info("prefix "+v, "value", v)
		if strings.Contains(b.String(), "fakecredential") || strings.Contains(b.String(), "fakefake") {
			t.Fatal(b.String())
		}
	}
}

// TestSecretValueDeviceTokens covers the log-privacy audit finding that opaque device tokens
// (smush_dat_ access, smush_drt_ refresh, internal/devices/tokens.go) survived message redaction.
func TestSecretValueDeviceTokens(t *testing.T) {
	long := "smush_dat_abcdefghijklmnopqrstuvwxyz0123456789"
	refresh := "smush_drt_ABCDEFGHIJKLMNOPQRSTUVWXYZ012345"
	for _, tc := range []struct {
		name   string
		input  string
		want   string
		absent string
	}{
		{name: "access in message", input: "sync rejected " + long, want: "sync rejected [redacted]", absent: long},
		{name: "refresh in attribute", input: refresh, want: "[redacted]", absent: refresh},
		{name: "prefix word kept", input: "rotate smush_dat_ on renewal", want: "rotate smush_dat_ on renewal", absent: "[redacted]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var b bytes.Buffer
			NewLogger(&b, slog.LevelInfo).Info(tc.input, "value", tc.input)
			got := b.String()
			if strings.Contains(got, tc.absent) {
				t.Fatalf("leaked %q: %s", tc.absent, got)
			}
			if !strings.Contains(got, tc.want) {
				t.Fatalf("want %q in %s", tc.want, got)
			}
		})
	}
}
func TestMetricsGolden(t *testing.T) {
	r := NewRegistry()
	r.Add("smush_http_requests_total", 2, "/x", "200")
	r.Set("smush_jobs_queue_depth", 3)
	r.Observe("smush_build_duration_seconds", 0.1)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	want := `# TYPE smush_build_duration_seconds histogram
smush_build_duration_seconds_bucket{le="0.005"} 0
smush_build_duration_seconds_bucket{le="0.01"} 0
smush_build_duration_seconds_bucket{le="0.025"} 0
smush_build_duration_seconds_bucket{le="0.05"} 0
smush_build_duration_seconds_bucket{le="0.1"} 1
smush_build_duration_seconds_bucket{le="0.25"} 1
smush_build_duration_seconds_bucket{le="0.5"} 1
smush_build_duration_seconds_bucket{le="1"} 1
smush_build_duration_seconds_bucket{le="2.5"} 1
smush_build_duration_seconds_bucket{le="5"} 1
smush_build_duration_seconds_bucket{le="10"} 1
smush_build_duration_seconds_bucket{le="+Inf"} 1
smush_build_duration_seconds_sum 0.1
smush_build_duration_seconds_count 1
# TYPE smush_device_sync_age_seconds gauge
# TYPE smush_http_request_duration_seconds histogram
# TYPE smush_http_requests_total counter
smush_http_requests_total{route="/x",code="200"} 2
# TYPE smush_job_outcomes_total counter
# TYPE smush_jobs_queue_depth gauge
smush_jobs_queue_depth 3
# TYPE smush_rollbacks_total counter
# TYPE smush_runtime_exceptions_total counter
`
	if w.Body.String() != want {
		t.Fatalf("got:\n%s\nwant:\n%s", w.Body.String(), want)
	}
}
func TestAppLogs(t *testing.T) {
	db := testutil.DB(t)
	for _, q := range []string{
		`INSERT INTO apps(id,app_key,slug,display_name,status,created_at,updated_at) VALUES('a','a','a','A','active','x','x'),('b','b','b','B','active','x','x')`,
		`INSERT INTO devices(id,label,platform,jwk_thumbprint,public_jwk,runtime_version,status,created_at) VALUES('d','D','test','d','{}','1','active','x'),('e','E','test','e','{}','1','active','x')`,
		`INSERT INTO deployments(id,device_id,app_id,sequence,desired_generation,status,created_by,created_at,updated_at) VALUES('dep','d','a',1,1,'healthy','test','x','x')`,
		`WITH RECURSIVE n(x) AS (VALUES(1) UNION ALL SELECT x+1 FROM n WHERE x<5000) INSERT INTO app_logs(app_id,source,level,message,created_at) SELECT 'a','server','info','old','2026-01-01T00:00:00Z' FROM n`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	s := &Service{DB: db}
	if err := s.Insert(context.Background(), AppLog{AppID: "b", Source: "server", Level: "info", Message: "other"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Insert(context.Background(), AppLog{AppID: "a", Source: "server", Level: "info", Message: strings.Repeat("é", 1100) + " Bearer fake"}); err != nil {
		t.Fatal(err)
	}
	var count int
	var min int
	if err := db.QueryRow(`SELECT count(*),min(id) FROM app_logs WHERE app_id='a'`).Scan(&count, &min); err != nil || count != 5000 || min != 2 {
		t.Fatalf("ring count=%d min=%d err=%v", count, min, err)
	}
	var msg string
	if err := db.QueryRow(`SELECT message FROM app_logs WHERE app_id='a' ORDER BY id DESC LIMIT 1`).Scan(&msg); err != nil || len(msg) > 2048 {
		t.Fatalf("message length %d err %v", len(msg), err)
	}
	call := func(actor *httpx.Actor, body string, max int64) error {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/device/logs", strings.NewReader(body))
		r = r.WithContext(httpx.WithActor(r.Context(), actor))
		if max > 0 {
			r.Body = http.MaxBytesReader(w, r.Body, max)
		}
		return s.upload(w, r)
	}
	device := &httpx.Actor{Kind: httpx.ActorDevice, ID: "d"}
	if err := call(device, `{"appUuid":"b","entries":[]}`, 0); err == nil {
		t.Fatal("undeployed app accepted")
	}
	if err := call(device, `{"appUuid":"a","entries":[{"level":"warn","message":"Bearer fake-credential","at":"2026-01-02T00:00:00Z"}]}`, 0); err != nil {
		t.Fatal(err)
	}
	if err := call(device, `{"appUuid":"a","entries":[`+strings.Repeat(`{},`, 100)+`{}]}`, 0); err == nil {
		t.Fatal("101 entries accepted")
	}
	routes := Routes(&httpx.Deps{DB: db})
	var max int64
	for _, r := range routes {
		if r.Pattern == "/device/logs" {
			max = r.MaxBody
		}
	}
	if max != 64<<10 {
		t.Fatalf("max body %d", max)
	}
	if err := call(device, `{"appUuid":"a","entries":[{"message":"`+strings.Repeat("x", int(max))+`"}]}`, max); err == nil {
		t.Fatal("oversized body accepted")
	}
	request := func(query string, actor *httpx.Actor) httpx.Page[AppLog] {
		t.Helper()
		w := httptest.NewRecorder()
		r := httptest.NewRequest("GET", "/admin/logs?"+query, nil)
		r = r.WithContext(httpx.WithActor(r.Context(), actor))
		if err := s.list(w, r); err != nil {
			t.Fatal(err)
		}
		var p httpx.Page[AppLog]
		if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	admin := &httpx.Actor{Kind: httpx.ActorAdmin}
	p := request("app=a&device=d&level=warn&since=2026-01-02T00%3A00%3A00Z", admin)
	if len(p.Items) != 1 || strings.Contains(p.Items[0].Message, "fake-credential") {
		t.Fatalf("filtered page %+v", p)
	}
	p = request("app=a&limit=2", admin)
	if len(p.Items) != 2 || p.NextCursor == nil {
		t.Fatalf("page %+v", p)
	}
	p2 := request("app=a&limit=2&cursor="+*p.NextCursor, admin)
	if len(p2.Items) != 2 || p2.Items[0].ID <= p.Items[1].ID {
		t.Fatalf("next page %+v", p2)
	}
	restricted := &httpx.Actor{Kind: httpx.ActorAdmin, AppIDs: []string{"b"}}
	p = request("", restricted)
	for _, v := range p.Items {
		if v.AppID != "b" {
			t.Fatal(fmt.Sprint(v))
		}
	}
}
