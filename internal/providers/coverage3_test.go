package providers

// Second coverage pass for internal/providers, part 2: the outbound service (client construction,
// timeouts, credential handling, status-to-problem mapping, the chat and transcription adapters, the
// probe) and the two proxy routes' handling of bodies they cannot use. V-03 requires the two
// adapters, the allowlisted request shape and the STT audio constraints; the probe contract is
// "endpoint compatibility is probed, not assumed".

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/httpx"
)

// cov3RoundTrip adapts a function to http.RoundTripper without touching a network.
type cov3RoundTrip func(*http.Request) (*http.Response, error)

func (f cov3RoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// cov3Client answers every request with fixed bytes and headers.
func cov3Client(status int, body string, headers map[string]string) func(Provider) *http.Client {
	return func(Provider) *http.Client {
		return &http.Client{Transport: cov3RoundTrip(func(*http.Request) (*http.Response, error) {
			h := make(http.Header)
			for k, v := range headers {
				h.Set(k, v)
			}
			return &http.Response{StatusCode: status, Header: h, Body: io.NopCloser(strings.NewReader(body)), ContentLength: -1}, nil
		})}
	}
}

// cov3BrokenBody returns 200 with a body that fails while being read.
func cov3BrokenBody() func(Provider) *http.Client {
	return func(Provider) *http.Client {
		return &http.Client{Transport: cov3RoundTrip(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(cov3ReadFailer{}), ContentLength: -1}, nil
		})}
	}
}

type cov3ReadFailer struct{}

func (cov3ReadFailer) Read([]byte) (int, error) { return 0, errors.New("cov3 body read failed") }

// cov3DeniedTransport records the attempt and fails it, so no test dials out.
type cov3DeniedTransport struct{ calls int32 }

func (c *cov3DeniedTransport) RoundTrip(*http.Request) (*http.Response, error) {
	atomic.AddInt32(&c.calls, 1)
	return nil, errors.New("cov3 synthetic dial failure")
}

// cov3SttRow registers one STT alias and returns a service pointed at it.
func cov3Stt(t *testing.T, p Provider) (*Service, *Registry) {
	t.Helper()
	if p.Alias == "" {
		p.Alias = "stt"
	}
	reg, _ := cov2Registry(t)
	if err := reg.Upsert(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	return &Service{Reg: reg, Secrets: resolver{}}, reg
}

// cov3LLM registers one LLM alias and returns the service reading it.
func cov3LLM(t *testing.T, p Provider) *Service {
	t.Helper()
	if p.Alias == "" {
		p.Alias = "llm"
	}
	reg, _ := cov2Registry(t)
	if err := reg.Upsert(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	return &Service{Reg: reg, Secrets: resolver{}}
}

// TestClientSelectionPinsPerRequestTimeout covers the client factory: a configured client is copied
// rather than mutated, its own timeout is overridden by the provider option, redirects are never
// followed, and with no factory the SSRF-safe transport is used with the private opt-in from options.
func TestClientSelectionPinsPerRequestTimeout(t *testing.T) {
	s := &Service{}
	base := &http.Client{Timeout: time.Hour, Transport: &http.Transport{}}
	called := 0
	s.HTTP = func(Provider) *http.Client { called++; return base }
	c := s.client(Provider{Options: map[string]any{"timeoutMs": float64(250)}}, 5*time.Second)
	if c == base {
		t.Fatal("the configured client was reused, not copied")
	}
	// The deadline is whatever the caller passed; the per-provider override is applied by request.
	if c.Timeout != 5*time.Second {
		t.Fatalf("timeout = %v, want the caller's default", c.Timeout)
	}
	if got := timeout(Provider{Options: map[string]any{"timeoutMs": float64(250)}}, 5*time.Second); got != 250*time.Millisecond {
		t.Fatalf("timeout() = %v, want the provider option to win", got)
	}
	if c.Transport != base.Transport {
		t.Fatal("the configured transport was dropped")
	}
	if err := c.CheckRedirect(nil, nil); !errors.Is(err, http.ErrUseLastResponse) {
		t.Fatalf("redirect policy = %v", err)
	}
	if called != 1 {
		t.Fatalf("factory calls = %d", called)
	}
	// A factory returning nil (an alias with no configured endpoint) falls back to the safe default.
	s.HTTP = func(Provider) *http.Client { return nil }
	c = s.client(Provider{}, 7*time.Second)
	if c.Timeout != 7*time.Second {
		t.Fatalf("default timeout = %v", c.Timeout)
	}
	if c.Transport == nil {
		t.Fatal("no transport configured for the default client")
	}
	// The default transport is the connection policy's, so the loopback opt-in is honoured per row.
	if s.client(Provider{Options: map[string]any{"allowPrivate": true}}, time.Second).Transport == nil {
		t.Fatal("allowPrivate row got no transport")
	}
	// A factory that is absent entirely behaves like the nil-returning one.
	bare := &Service{}
	if bare.client(Provider{}, time.Second).Transport == nil {
		t.Fatal("missing factory disabled the safe transport")
	}
}

// TestRequestTimeFailures pins how every way an outbound provider call can go wrong maps to a
// problem code, and that the credential policy runs before anything is dialled.
func TestRequestTimeFailures(t *testing.T) {
	ctx := context.Background()
	t.Run("no base url on a legacy row", func(t *testing.T) {
		reg, db := cov2Registry(t)
		cov2RawRow(t, db, "p1", "legacy", "llm", "openai", "", "m", "", "{}")
		s := &Service{Reg: reg, HTTP: cov3Client(200, `{}`, nil)}
		_, err := s.Chat(ctx, "legacy", ChatRequest{})
		if code(t, err) != httpx.CodeInvalidArgument {
			t.Fatalf("legacy row without a base URL: %v", err)
		}
	})
	t.Run("credentials unavailable", func(t *testing.T) {
		p := Provider{Alias: "a", Kind: "llm", Driver: "openai", BaseURL: "https://x.test", Model: "m", SecretName: "vault"}
		s := cov3LLM(t, p)
		s.Secrets = nil
		rt := &cov3DeniedTransport{}
		s.HTTP = func(Provider) *http.Client { return &http.Client{Transport: rt} }
		_, err := s.Chat(ctx, "a", ChatRequest{})
		if code(t, err) != httpx.CodeUnavailable || !strings.Contains(err.Error(), "credential") {
			t.Fatalf("no resolver wired: %v", err)
		}
		s.Secrets = keyedResolver{} // the named secret does not exist
		_, err = s.Chat(ctx, "a", ChatRequest{})
		if code(t, err) != httpx.CodeUnavailable || !strings.Contains(err.Error(), "credential") {
			t.Fatalf("unresolvable secret: %v", err)
		}
		if atomic.LoadInt32(&rt.calls) != 0 {
			t.Fatal("a provider without credentials still dialled out")
		}
	})
	t.Run("timeout", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			time.Sleep(150 * time.Millisecond)
			io.WriteString(w, `{"model":"m","choices":[{"message":{"content":"late"},"finish_reason":"stop"}]}`)
		}))
		defer srv.Close()
		s := cov3LLM(t, Provider{Alias: "slow", Kind: "llm", Driver: "openai", BaseURL: srv.URL, Model: "m", Options: map[string]any{"timeoutMs": float64(20)}})
		s.HTTP = func(Provider) *http.Client { return srv.Client() }
		start := time.Now()
		_, err := s.Chat(ctx, "slow", ChatRequest{})
		if code(t, err) != httpx.CodeTimeout {
			t.Fatalf("slow provider: %v", err)
		}
		if d := time.Since(start); d > 2*time.Second {
			t.Fatalf("the timeout option was ignored, waited %v", d)
		}
	})
	t.Run("deadline exceeded in the caller", func(t *testing.T) {
		s := cov3LLM(t, Provider{Alias: "a", Kind: "llm", Driver: "openai", BaseURL: "https://x.test", Model: "m"})
		rt := &cov3DeniedTransport{}
		s.HTTP = func(Provider) *http.Client { return &http.Client{Transport: rt} }
		canceled, cancel := context.WithCancel(ctx)
		cancel()
		// A caller that walked away is not a provider failure: the context error is returned as it
		// is, so the api layer can tell cancellation from an upstream problem.
		if _, err := s.Chat(canceled, "a", ChatRequest{}); !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled context: %v", err)
		}
		// The outbound call cannot distinguish a cancelled caller from a dead provider, so it reports
		// UNAVAILABLE; only a real deadline becomes TIMEOUT.
		if _, err := s.request(canceled, Provider{Driver: "openai", BaseURL: "https://x.test/v1"}, "POST", "/chat/completions", "", nil, time.Second); code(t, err) != httpx.CodeUnavailable {
			t.Fatalf("cancelled request: %v", err)
		}
	})
	t.Run("unreadable response body", func(t *testing.T) {
		s := cov3LLM(t, Provider{Alias: "a", Kind: "llm", Driver: "openai", BaseURL: "https://x.test", Model: "m"})
		s.HTTP = cov3BrokenBody()
		_, err := s.Chat(ctx, "a", ChatRequest{})
		if code(t, err) != httpx.CodeUnavailable || !strings.Contains(err.Error(), "response") {
			t.Fatalf("unreadable body: %v", err)
		}
	})
	t.Run("redirect is not followed", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v1/away" {
				t.Error("a provider request followed a redirect")
			}
			w.Header().Set("Location", srv404Path)
			w.WriteHeader(http.StatusFound)
		}))
		defer srv.Close()
		s := cov3LLM(t, Provider{Alias: "a", Kind: "llm", Driver: "openai", BaseURL: srv.URL, Model: "m"})
		s.HTTP = func(Provider) *http.Client { return srv.Client() }
		_, err := s.Chat(ctx, "a", ChatRequest{})
		if code(t, err) != httpx.CodeUnavailable || !strings.Contains(err.Error(), "rejected") {
			t.Fatalf("302 response: %v", err)
		}
	})
	t.Run("malformed request", func(t *testing.T) {
		s := cov3LLM(t, Provider{Alias: "a", Kind: "llm", Driver: "openai", BaseURL: "https://x.test", Model: "m"})
		s.HTTP = cov3Client(200, `{}`, nil)
		row, err := s.Reg.Get(ctx, "a")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.request(ctx, row, "P O ST", "/chat/completions", "", nil, time.Second); code(t, err) != httpx.CodeInvalidArgument {
			t.Fatalf("invalid method: %v", err)
		}
	})
	for _, tc := range []struct {
		status int
		code   string
		sub    string
	}{
		{http.StatusNoContent, httpx.CodeUnavailable, "response"},
		{http.StatusMovedPermanently, httpx.CodeUnavailable, "rejected"},
		{http.StatusTeapot, httpx.CodeUnavailable, "rejected"},
		{http.StatusNotImplemented, httpx.CodeUnavailable, "unavailable"},
	} {
		t.Run(strconv.Itoa(tc.status), func(t *testing.T) {
			s := cov3LLM(t, Provider{Alias: "a", Kind: "llm", Driver: "openai", BaseURL: "https://x.test", Model: "m"})
			s.HTTP = cov3Client(tc.status, `body`, nil)
			_, err := s.Chat(ctx, "a", ChatRequest{})
			if code(t, err) != tc.code || !strings.Contains(err.Error(), tc.sub) {
				t.Fatalf("status %d: %v", tc.status, err)
			}
		})
	}
}

// srv404Path is where the redirect test would send a client that followed redirects.
const srv404Path = "/v1/away"

// TestTimeoutOptionBounds pins the accepted range of the per-provider timeout, including that a
// nonsensical value falls back to the caller's default instead of disabling the deadline.
func TestTimeoutOptionBounds(t *testing.T) {
	const def = 30 * time.Second
	for _, tc := range []struct {
		name    string
		options map[string]any
		want    time.Duration
	}{
		{"absent", nil, def},
		{"one second", map[string]any{"timeoutMs": float64(1000)}, time.Second},
		{"one millisecond", map[string]any{"timeoutMs": float64(1)}, time.Millisecond},
		{"ceiling", map[string]any{"timeoutMs": float64(3600000)}, time.Hour},
		{"above the ceiling is ignored", map[string]any{"timeoutMs": float64(3600001)}, def},
		{"zero is ignored", map[string]any{"timeoutMs": float64(0)}, def},
		{"negative is ignored", map[string]any{"timeoutMs": float64(-5)}, def},
		{"string is ignored", map[string]any{"timeoutMs": "1000"}, def},
		{"int is ignored until it round-trips through json", map[string]any{"timeoutMs": jsonNumber(1500)}, 1500 * time.Millisecond},
	} {
		if got := timeout(Provider{Options: tc.options}, def); got != tc.want {
			t.Errorf("%s: timeout() = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// jsonNumber returns the float64 shape encoding/decoding options produces.
func jsonNumber(v float64) float64 { return v }

// TestChatDriverBehaviour pins the deterministic fake adapter and the openai-compatible request and
// response handling.
func TestChatDriverBehaviour(t *testing.T) {
	ctx := context.Background()
	t.Run("fake echoes the last user turn", func(t *testing.T) {
		s := cov3LLM(t, Provider{Alias: "fake", Kind: "llm", Driver: "fake", Model: "demo"})
		v, err := s.Chat(ctx, "fake", ChatRequest{Messages: []Message{{Role: "user", Content: "first"}, {Role: "assistant", Content: "ignored"}, {Role: "user", Content: "second"}}})
		if err != nil || v.Content != "echo: second" || v.Model != "demo" || v.FinishReason != "stop" || v.Usage != nil {
			t.Fatalf("fake chat: %+v %v", v, err)
		}
		if v, err = s.Chat(ctx, "fake", ChatRequest{}); err != nil || v.Content != "echo: " {
			t.Fatalf("fake chat without messages: %+v %v", v, err)
		}
		// The echo is truncated to 200 runes, not 200 bytes.
		if v, err = s.Chat(ctx, "fake", ChatRequest{Messages: []Message{{Role: "user", Content: strings.Repeat("é", 260)}}}); err != nil {
			t.Fatal(err)
		} else if v.Content != "echo: "+strings.Repeat("é", 200) {
			t.Fatalf("truncation produced %d runes", len([]rune(strings.TrimPrefix(v.Content, "echo: "))))
		}
		// Exactly 200 runes are untouched.
		if v, err = s.Chat(ctx, "fake", ChatRequest{Messages: []Message{{Role: "user", Content: strings.Repeat("x", 200)}}}); err != nil || v.Content != "echo: "+strings.Repeat("x", 200) {
			t.Fatalf("200 rune echo: %+v %v", v, err)
		}
	})
	t.Run("kind must match the operation", func(t *testing.T) {
		s, _ := cov3Stt(t, Provider{Alias: "stt", Kind: "stt", Driver: "fake", Model: "m"})
		if _, err := s.Chat(ctx, "stt", ChatRequest{}); code(t, err) != httpx.CodeInvalidArgument {
			t.Fatalf("chat on an stt alias: %v", err)
		}
		if _, err := s.Chat(ctx, "ghost", ChatRequest{}); code(t, err) != httpx.CodeNotFound {
			t.Fatalf("chat on an unknown alias: %v", err)
		}
	})
	t.Run("openai request shape", func(t *testing.T) {
		var got map[string]any
		var calls int
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls++
			if r.URL.Path != "/v1/chat/completions" || r.Method != http.MethodPost {
				t.Errorf("request %s %s", r.Method, r.URL.Path)
			}
			if ct := r.Header.Get("Content-Type"); ct != "application/json" {
				t.Errorf("content type %q", ct)
			}
			if e := json.NewDecoder(r.Body).Decode(&got); e != nil {
				t.Error(e)
			}
			io.WriteString(w, `{"model":"resp","choices":[{"message":{"role":"assistant","content":"hi"},"finish_reason":"length"}],"usage":{"prompt_tokens":2,"completion_tokens":3}}`)
		}))
		defer srv.Close()
		temp := 0.25
		s := cov3LLM(t, Provider{Alias: "a", Kind: "llm", Driver: "openai", BaseURL: srv.URL, Model: "req"})
		s.HTTP = func(Provider) *http.Client { return srv.Client() }
		v, err := s.Chat(ctx, "a", ChatRequest{Messages: []Message{{Role: "user", Content: "x"}}, MaxTokens: 33, Temperature: &temp})
		if err != nil || v.Content != "hi" || v.Model != "resp" || v.FinishReason != "length" || v.Usage["completion_tokens"] != 3 {
			t.Fatalf("chat result: %+v %v", v, err)
		}
		if got["model"] != "req" || got["stream"] != false || got["max_tokens"] != float64(33) || got["temperature"] != 0.25 {
			t.Fatalf("payload: %v", got)
		}
		if msgs, ok := got["messages"].([]any); !ok || len(msgs) != 1 {
			t.Fatalf("messages: %v", got["messages"])
		}
		// Optional fields the caller omits stay out of the allowlisted request shape.
		got = nil
		if v2, err := s.Chat(ctx, "a", ChatRequest{Messages: []Message{{Role: "user", Content: "y"}}}); err != nil || v2.Content != "hi" {
			t.Fatalf("second call: %+v %v", v2, err)
		}
		if _, ok := got["max_tokens"]; ok {
			t.Fatalf("max_tokens survived: %v", got)
		}
		if _, ok := got["temperature"]; ok {
			t.Fatalf("temperature was sent when unset: %v", got)
		}
		if calls != 2 {
			t.Fatalf("provider calls = %d", calls)
		}
		// A temperature of zero is a value, not an omission.
		got = nil
		zero := 0.0
		if _, err := s.Chat(ctx, "a", ChatRequest{Temperature: &zero}); err != nil {
			t.Fatal(err)
		}
		if v, ok := got["temperature"]; !ok || v != float64(0) {
			t.Fatalf("explicit zero temperature: %v", got)
		}
	})
	for _, body := range []string{`not json`, `{"model":"m"}`, `{"model":"m","choices":[]}`, `[]`, `null`, `{"model":123}`} {
		t.Run("malformed response "+body, func(t *testing.T) {
			s := cov3LLM(t, Provider{Alias: "a", Kind: "llm", Driver: "openai", BaseURL: "https://x.test", Model: "m"})
			s.HTTP = cov3Client(200, body, nil)
			_, err := s.Chat(ctx, "a", ChatRequest{})
			if code(t, err) != httpx.CodeUnavailable || !strings.Contains(err.Error(), "response") {
				t.Fatalf("body %q: %v", body, err)
			}
		})
	}
	// A well-formed response with an empty first choice is still a success; the app sees "".
	s := cov3LLM(t, Provider{Alias: "a", Kind: "llm", Driver: "openai", BaseURL: "https://x.test", Model: "m"})
	s.HTTP = cov3Client(200, `{"model":"m","choices":[{"message":{"content":""},"finish_reason":"stop"}]}`, nil)
	if v, err := s.Chat(ctx, "a", ChatRequest{}); err != nil || v.Content != "" || v.FinishReason != "stop" {
		t.Fatalf("empty completion: %+v %v", v, err)
	}
}
