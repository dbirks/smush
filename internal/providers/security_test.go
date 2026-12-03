package providers

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/testutil"
)

type sensitiveResolver struct{}

func (sensitiveResolver) Resolve(context.Context, string) ([]byte, error) {
	return []byte("sk-test-FAKE-123"), nil
}

func TestOversizedProviderResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, strings.Repeat("x", (1<<20)+1)) }))
	defer server.Close()
	reg := NewRegistry(testutil.DB(t), nil)
	if err := reg.Upsert(context.Background(), Provider{Alias: "llm", Kind: "llm", Driver: "openai", BaseURL: server.URL, Model: "m"}); err != nil {
		t.Fatal(err)
	}
	s := Service{Reg: reg, HTTP: func(Provider) *http.Client { return server.Client() }}
	_, err := s.Chat(context.Background(), "llm", ChatRequest{})
	p, ok := err.(*httpx.Problem)
	if !ok || p.Code != httpx.CodeQuota {
		t.Fatalf("oversized response: %v", err)
	}
}

func TestSecretNeverExposedOnProviderFailure(t *testing.T) {
	const secret = "sk-test-FAKE-123"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+secret {
			t.Error("missing vault credential")
		}
		http.Error(w, secret, http.StatusUnauthorized)
	}))
	defer server.Close()
	reg := NewRegistry(testutil.DB(t), nil)
	if err := reg.Upsert(context.Background(), Provider{Alias: "llm", Kind: "llm", Driver: "openai", BaseURL: server.URL, Model: "m", SecretName: "vault", Options: loopbackOpts}); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	s := Service{Reg: reg, Secrets: sensitiveResolver{}, Log: slog.New(slog.NewJSONHandler(&logs, nil)), HTTP: func(Provider) *http.Client { return server.Client() }}
	req := httptest.NewRequest(http.MethodPost, "/providers/llm/chat?app=app", strings.NewReader(`{"messages":[]}`))
	req.Header.Set("Idempotency-Key", "test-key")
	req.SetPathValue("alias", "llm")
	req = req.WithContext(httpx.WithActor(req.Context(), &httpx.Actor{Kind: httpx.ActorAdmin, Scopes: []string{"dev"}}))
	w := httptest.NewRecorder()
	var err error
	for _, route := range Routes(reg, &s) {
		if route.Pattern == "/providers/{alias}/chat" {
			err = route.Handler(w, req)
			break
		}
	}
	if err == nil {
		t.Fatal("expected provider error")
	}
	httpx.WriteError(w, req, err)
	for name, output := range map[string]string{"error": err.Error(), "logs": logs.String(), "JSON response": w.Body.String()} {
		if strings.Contains(output, secret) {
			t.Errorf("secret leaked in %s", name)
		}
	}
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status: %d", w.Code)
	}
}

func TestDefaultTransportAddressPolicy(t *testing.T) {
	s := Service{}
	for _, tc := range []struct {
		allow   bool
		address string
		denied  bool
	}{
		{false, "169.254.169.254:80", true}, {true, "169.254.169.254:80", true},
		{false, "100.100.100.200:80", true}, {true, "100.100.100.200:80", true},
		{false, "10.0.0.1:80", true}, {true, "10.0.0.1:80", false},
	} {
		client := s.client(Provider{Options: map[string]any{"allowPrivate": tc.allow}}, time.Second)
		tr, ok := client.Transport.(*http.Transport)
		if !ok || tr.Proxy != nil || tr.DialContext == nil {
			t.Fatal("expected safe transport without proxy")
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		conn, err := tr.DialContext(ctx, "tcp", tc.address)
		if conn != nil {
			conn.Close()
		}
		if err == nil || strings.Contains(err.Error(), "DENIED") != tc.denied {
			t.Errorf("allowPrivate=%v address=%s: %v", tc.allow, tc.address, err)
		}
	}
}
