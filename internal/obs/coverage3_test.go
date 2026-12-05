package obs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/dbirks/smush/internal/httpx"
)

// TestLoggersCarryContextIDs pins the correlation-ID half of O-01: request ids and the ids a
// handler attached with WithIDs reach every line Logger(ctx) writes, still redacted.
func TestLoggersCarryContextIDs(t *testing.T) {
	var b bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(NewLogger(&b, slog.LevelInfo))
	t.Cleanup(func() { slog.SetDefault(prev) })

	ctx := context.Background()
	// Without a request id or attached attrs, Logger must still return a usable logger.
	Logger(ctx).Info("bare line")
	if !strings.Contains(b.String(), `"msg":"bare line"`) {
		t.Fatalf("bare line = %s", b.String())
	}
	if strings.Contains(b.String(), "requestId") {
		t.Fatalf("invented a request id: %s", b.String())
	}
	b.Reset()

	// WithIDs accumulates across nesting and copies the parent's attrs.
	ctx = WithIDs(ctx, slog.String("appId", "a"))
	ctx = WithIDs(ctx, slog.String("deviceId", "d"), slog.String("promptToken", "smush_adm_"+"abcdefghijklmnopqrstuvwxyz0123456789"))
	ctx = httpx.WithRequestID(ctx, "req-42")
	Logger(ctx).Info("sync done", "jobId", "j1")
	var rec map[string]any
	if err := json.Unmarshal(b.Bytes(), &rec); err != nil {
		t.Fatalf("%v in %s", err, b.String())
	}
	for k, want := range map[string]string{"requestId": "req-42", "appId": "a", "deviceId": "d", "jobId": "j1"} {
		if got := rec[k]; got != want {
			t.Fatalf("%s = %#v, want %q in %s", k, got, want, b.String())
		}
	}
	if !strings.Contains(b.String(), "[redacted]") {
		t.Fatalf("WithIDs attr holding a token was not redacted: %s", b.String())
	}
	// The parent context is untouched by the nested WithIDs call.
	if ids, _ := ctx.Value(idsKey{}).([]slog.Attr); len(ids) != 3 {
		t.Fatalf("attached attrs = %d, want 3", len(ids))
	}
}

// cov2Lazy is a LogValuer: the handler must resolve it before redacting.
type cov2Lazy string

func (l cov2Lazy) LogValue() slog.Value { return slog.StringValue(string(l)) }

// TestHandlerRedactsStructuredValues checks the attr paths the logger relies on: nested groups,
// error values inside containers, values JSON cannot encode, and slices.
func TestHandlerRedactsStructuredValues(t *testing.T) {
	t.Run("group", func(t *testing.T) {
		var b bytes.Buffer
		NewLogger(&b, slog.LevelInfo).Info("deploy", "jobId", "j9", slog.Group("body", slog.String("note", "Bearer fakecre"), slog.Any("err", errors.New("plain cause"))))
		if strings.Contains(b.String(), "fakecre") {
			t.Fatalf("group member leaked: %s", b.String())
		}
		if !strings.Contains(b.String(), "plain cause") {
			t.Fatalf("error inside a group lost its message: %s", b.String())
		}
	})
	t.Run("unencodable value", func(t *testing.T) {
		var b bytes.Buffer
		NewLogger(&b, slog.LevelInfo).Info("state", "value", func() {})
		if !strings.Contains(b.String(), `"value":"[redacted]"`) {
			t.Fatalf("unencodable attr = %s", b.String())
		}
	})
	t.Run("slice of secrets", func(t *testing.T) {
		var b bytes.Buffer
		NewLogger(&b, slog.LevelInfo).Info("headers", "list", []string{"DPoP fakecre", "benign"})
		if strings.Contains(b.String(), "fakecre") || !strings.Contains(b.String(), "benign") {
			t.Fatalf("slice attrs = %s", b.String())
		}
	})
	t.Run("lazy value", func(t *testing.T) {
		var b bytes.Buffer
		lazy := slog.Any("built", cov2Lazy("Bearer lazysecret"))
		if got := clean(lazy); got.Value.String() != "[redacted]" {
			t.Fatalf("lazy attr = %#v, want it resolved and redacted", got.Value)
		}
		NewLogger(&b, slog.LevelInfo).Info("x", lazy)
		if strings.Contains(b.String(), "lazysecret") {
			t.Fatalf("lazy value leaked: %s", b.String())
		}
	})
	t.Run("sensitive group attrs", func(t *testing.T) {
		var b bytes.Buffer
		NewLogger(&b, slog.LevelInfo).WithGroup("prompt").With("text", "verbatim private text", "n", 3).Info("tick")
		if strings.Contains(b.String(), "verbatim private text") {
			t.Fatalf("attr inside a sensitive group leaked: %s", b.String())
		}
		if !strings.Contains(b.String(), `"text":"[redacted]"`) {
			t.Fatalf("attr not replaced by the marker: %s", b.String())
		}
	})
	t.Run("level gate", func(t *testing.T) {
		var b bytes.Buffer
		l := NewLogger(&b, slog.LevelWarn)
		if l.Enabled(context.Background(), slog.LevelInfo) {
			t.Fatal("Info enabled on a warn-level logger")
		}
		l.Info("dropped")
		if b.Len() != 0 {
			t.Fatalf("dropped line was written: %s", b.String())
		}
		l.Warn("kept")
		if !strings.Contains(b.String(), "kept") {
			t.Fatalf("warn line missing: %s", b.String())
		}
	})
}

// TestNormErrorsAndCleanInternals drives the redaction helpers directly: containers are copied, the
// recursion is bounded, and only error-shaped values are replaced by their message.
func TestNormErrorsAndCleanInternals(t *testing.T) {
	if got, ok := errorText(nil); got != "" || ok {
		t.Fatalf("errorText(nil) = %q,%v", got, ok)
	}
	if _, ok := errorText("not an error"); ok {
		t.Fatal("errorText accepted a string")
	}
	if _, ok := errorText((*ptrError)(nil)); ok {
		t.Fatal("errorText accepted a typed nil")
	}
	if got, ok := errorText(errors.New("boom")); !ok || got != "boom" {
		t.Fatalf("errorText = %q,%v", got, ok)
	}

	// Depth guard: past eight levels the value is passed through untouched.
	deep := any(errors.New("deep cause"))
	for i := 0; i < 10; i++ {
		deep = map[string]any{"k": deep}
	}
	outer, ok := normErrors(deep, 0).(map[string]any)
	if !ok {
		t.Fatal("top level map was not copied")
	}
	inner := outer
	for i := 0; i < 8; i++ {
		inner = inner["k"].(map[string]any)
	}
	if stopped, isMap := inner["k"].(map[string]any); !isMap {
		t.Fatalf("depth guard returned %#v, want the untouched container", inner["k"])
	} else if _, isErr := stopped["k"].(error); !isErr {
		t.Fatalf("guard replaced the error anyway: %#v", stopped["k"])
	}

	// []any and []map[string]any are copied with their errors rendered.
	orig := []any{errors.New("cause one"), "plain"}
	cp, ok := normErrors(orig, 0).([]any)
	if !ok || cp[0] != "cause one" || cp[1] != "plain" {
		t.Fatalf("[]any = %#v", cp)
	}
	if _, stillError := orig[0].(error); !stillError {
		t.Fatal("normErrors mutated the caller's slice")
	}
	maps := []map[string]any{{"err": errors.New("cause two")}}
	out, ok := normErrors(maps, 0).([]any)
	if !ok {
		t.Fatalf("[]map[string]any -> %#v, want []any", normErrors(maps, 0))
	}
	if got := out[0].(map[string]any)["err"]; got != "cause two" {
		t.Fatalf("nested error = %#v", got)
	}
	if _, stillError := maps[0]["err"].(error); !stillError {
		t.Fatal("normErrors mutated the caller's map")
	}
	// Scalars and other shapes pass through.
	if got := normErrors(42, 0); got != 42 {
		t.Fatalf("int = %#v", got)
	}
	if got := normErrors(struct{ A int }{1}, 0); got.(struct{ A int }).A != 1 {
		t.Fatalf("struct = %#v", got)
	}

	// clean: a secret key wins over any value, and a nil attr value survives.
	if got := clean(slog.Any("api_key", map[string]any{"a": 1})); got.Value.String() != "[redacted]" {
		t.Fatalf("secret key = %#v", got.Value)
	}
	if got := clean(slog.Any("empty", nil)); got.Value.Kind() != slog.KindAny {
		t.Fatalf("nil attr = %#v", got.Value)
	}
	// cleanAny redacts nested lists and secret-named members in place after marshalling.
	shapes := []any{[]any{[]any{"Bearer abcdef"}, map[string]any{"password": "x", "ok": "DPoP zzz"}}, nil, 1.5, true}
	if got := cleanAny(shapes); got == nil {
		t.Fatal("cleanAny dropped the value")
	}
	first := shapes[0].([]any)
	if s, _ := first[0].([]any)[0].(string); s != "[redacted]" {
		t.Fatalf("nested list item = %#v", first[0])
	}
}

// TestMetricsGuards pins that a misuse of the registry is dropped rather than corrupting a series
// or panicking: wrong arity, unknown name, and the wrong kind for the operation.
func TestMetricsGuards(t *testing.T) {
	r := NewRegistry()
	golden := func() string {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
		return w.Body.String()
	}
	base := golden()
	for _, misuse := range []func(){
		func() { r.Add("smush_nope", 1) },
		func() { r.Add("smush_http_requests_total", 1, "/only-one-label") },
		func() { r.Add("smush_http_requests_total", 1, "/x", "200", "extra") },
		func() { r.Add("smush_http_request_duration_seconds", 1) },
		func() { r.Add("smush_http_requests_total", -5, "/x", "200") },
		func() { r.Set("smush_nope", 1) },
		func() { r.Set("smush_http_requests_total", 1, "/x", "200") },
		func() { r.Set("smush_jobs_queue_depth", 1, "unexpected") },
		func() { r.Observe("smush_nope", 0.1) },
		func() { r.Observe("smush_jobs_queue_depth", 0.1) },
		func() { r.Observe("smush_build_duration_seconds", 0.1, "unexpected") },
	} {
		misuse()
	}
	if got := golden(); got != base {
		t.Fatalf("a rejected metric call changed the exposition:\n%s\n---\n%s", got, base)
	}

	// A registered metric with labels renders those labels; re-registering resets it.
	r.Register("cov2_queue", "gauge", []string{"queue"})
	r.Set("cov2_queue", 7, "build")
	r.Set("cov2_queue", 9, "deploy")
	r.Add("cov2_total", 1) // unknown until registered below
	r.Register("cov2_total", "counter", nil)
	r.Add("cov2_total", 3)
	body := golden()
	for _, want := range []string{"cov2_queue{queue=\"build\"} 7", "cov2_queue{queue=\"deploy\"} 9", "cov2_total 3"} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %q in\n%s", want, body)
		}
	}

	// Histograms accumulate every bucket at or above the sample, plus sum and count.
	r.Observe("smush_build_duration_seconds", 0.001)
	r.Observe("smush_build_duration_seconds", 60)
	body = golden()
	if !strings.Contains(body, "smush_build_duration_seconds_bucket{le=\"0.005\"} 1") ||
		!strings.Contains(body, "smush_build_duration_seconds_count 2") ||
		!strings.Contains(body, "smush_build_duration_seconds_sum 60.001") {
		t.Fatalf("histogram exposition:\n%s", body)
	}
	// Counters keep negative deltas out but a gauge may go down.
	r.Register("cov2_gauge", "gauge", nil)
	r.Set("cov2_gauge", -4)
	if body = golden(); !strings.Contains(body, "cov2_gauge -4") {
		t.Fatalf("negative gauge:\n%s", body)
	}

	// Concurrent writers land on the same series (the registry is the process-wide Default too).
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r.Add("smush_http_requests_total", 1, "/cov", "200")
		}()
	}
	wg.Wait()
	if body = golden(); !strings.Contains(body, `smush_http_requests_total{route="/cov",code="200"} 32`) {
		t.Fatalf("concurrent counter:\n%s", body)
	}
}
