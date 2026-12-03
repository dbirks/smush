package providers

import (
	"context"
	"encoding/json"
	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/testutil"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type resolver struct{}

func (resolver) Resolve(context.Context, string) ([]byte, error) {
	return []byte("fake-secret-value"), nil
}
func TestNormalize(t *testing.T) {
	for in, want := range map[string]string{"https://example.com/": "https://example.com/v1", "https://example.com/v1": "https://example.com/v1", "https://example.com/openai/v1/": "https://example.com/openai/v1"} {
		got, e := normalizeBaseURL(in)
		if e != nil || got != want {
			t.Fatalf("%s: %s %v", in, got, e)
		}
	}
}
func TestAdapters(t *testing.T) {
	db := testutil.DB(t)
	reg := NewRegistry(db, nil)
	ctx := context.Background()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fake-secret-value" {
			t.Error("missing credentials")
		}
		switch r.URL.Path {
		case "/v1/chat/completions":
			var v map[string]any
			if e := json.NewDecoder(r.Body).Decode(&v); e != nil {
				t.Error(e)
			}
			if len(v) != 3 || v["stream"] != false {
				t.Errorf("request: %v", v)
			}
			io.WriteString(w, `{"model":"test","choices":[{"message":{"content":"ok"},"finish_reason":"stop"}]}`)
		case "/v1/audio/transcriptions":
			if e := r.ParseMultipartForm(1 << 20); e != nil {
				t.Error(e)
			}
			if r.FormValue("model") != "test" || r.FormValue("language") != "en" {
				t.Error("multipart fields")
			}
			f, _, e := r.FormFile("file")
			if e != nil {
				t.Error(e)
			} else {
				f.Close()
			}
			io.WriteString(w, `{"text":"hello"}`)
		default:
			t.Errorf("path %s", r.URL.Path)
		}
	}))
	defer server.Close()
	for _, p := range []Provider{{Alias: "llm", Kind: "llm", Driver: "openai", BaseURL: server.URL, Model: "test", SecretName: "vault", Options: loopbackOpts}, {Alias: "stt", Kind: "stt", Driver: "openai", BaseURL: server.URL, Model: "test", SecretName: "vault", Options: loopbackOpts}, {Alias: "fake", Kind: "llm", Driver: "fake", Model: "demo"}} {
		if e := reg.Upsert(ctx, p); e != nil {
			t.Fatal(e)
		}
	}
	s := Service{Reg: reg, Secrets: resolver{}, HTTP: func(Provider) *http.Client { return server.Client() }}
	v, e := s.Chat(ctx, "llm", ChatRequest{Messages: []Message{{Role: "user", Content: "hi"}}})
	if e != nil || v.Content != "ok" {
		t.Fatalf("%v %v", v, e)
	}
	tr, e := s.Transcribe(ctx, "stt", TranscribeRequest{Audio: strings.NewReader("abc"), Filename: "clip.wav", MediaType: "audio/wav", Bytes: 3, Language: "en"})
	if e != nil || tr.Text != "hello" {
		t.Fatalf("%v %v", tr, e)
	}
	v, e = s.Chat(ctx, "fake", ChatRequest{Messages: []Message{{Role: "user", Content: "hi"}}})
	if e != nil || v.Content != "echo: hi" {
		t.Fatalf("%v %v", v, e)
	}
}

func TestErrorsAndLimits(t *testing.T) {
	db := testutil.DB(t)
	reg := NewRegistry(db, nil)
	ctx := context.Background()
	status := http.StatusUnauthorized
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte("fake-secret-value"))
	}))
	defer server.Close()
	if e := reg.Upsert(ctx, Provider{Alias: "llm", Kind: "llm", Driver: "openai", BaseURL: server.URL, Model: "m", SecretName: "vault", Options: loopbackOpts}); e != nil {
		t.Fatal(e)
	}
	s := Service{Reg: reg, Secrets: resolver{}, HTTP: func(Provider) *http.Client { return server.Client() }}
	for _, tc := range []struct {
		status int
		code   string
		retry  bool
	}{{401, "UNAVAILABLE", false}, {403, "UNAVAILABLE", false}, {429, "QUOTA", true}, {503, "UNAVAILABLE", true}} {
		status = tc.status
		_, e := s.Chat(ctx, "llm", ChatRequest{})
		p, ok := e.(*httpx.Problem)
		if !ok || p.Code != tc.code || p.Retryable != tc.retry || strings.Contains(e.Error(), "fake-secret-value") {
			t.Fatalf("status %d: %v", status, e)
		}
	}
	if e := reg.Upsert(ctx, Provider{Alias: "stt", Kind: "stt", Driver: "fake", Model: "m"}); e != nil {
		t.Fatal(e)
	}
	_, e := s.Transcribe(ctx, "stt", TranscribeRequest{Audio: strings.NewReader("x"), Filename: "x.wav", MediaType: "audio/wav", Bytes: 11 << 20})
	if e == nil {
		t.Fatal("oversized audio accepted")
	}
}
