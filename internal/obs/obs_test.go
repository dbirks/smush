package obs

import (
	"bytes"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRedaction(t *testing.T) {
	var b bytes.Buffer
	l := NewLogger(&b, slog.LevelInfo)
	l.With("password", "fake-password").Info("Bearer fake-bearer", "nested", map[string]any{"audio": "fake-audio", "message": "DPoP fake-dpop"}, "token", "fake-token", "other", "smush_adm_fakefakefakefakefakefake")
	for _, s := range []string{"fake-password", "fake-audio", "fake-dpop", "fake-token", "fake-bearer", "fakefake"} {
		if strings.Contains(b.String(), s) {
			t.Fatalf("leaked %q: %s", s, b.String())
		}
	}
}
func TestMetrics(t *testing.T) {
	r := NewRegistry()
	r.Add("smush_http_requests_total", 1, "/test", "200")
	r.Set("smush_jobs_queue_depth", 2)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	for _, want := range []string{"# TYPE smush_http_requests_total counter\nsmush_http_requests_total{route=\"/test\",code=\"200\"} 1\n", "# TYPE smush_jobs_queue_depth gauge\nsmush_jobs_queue_depth 2\n"} {
		if !strings.Contains(w.Body.String(), want) {
			t.Fatalf("missing %q in %s", want, w.Body.String())
		}
	}
}
