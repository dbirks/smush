package providers

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/testutil"
)

type countingTransport struct{ count int }

func (c *countingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	c.count++
	return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"model":"test","choices":[{"message":{"content":"ok"},"finish_reason":"stop"}]}`))}, nil
}
func TestChatIdempotency(t *testing.T) {
	reg := NewRegistry(testutil.DB(t), nil)
	if err := reg.Upsert(context.Background(), Provider{Alias: "llm", Kind: "llm", Driver: "openai", BaseURL: "https://example.test", Model: "m"}); err != nil {
		t.Fatal(err)
	}
	transport := &countingTransport{}
	svc := &Service{Reg: reg, HTTP: func(Provider) *http.Client { return &http.Client{Transport: transport} }}
	var h httpx.HandlerFunc
	for _, rt := range Routes(reg, svc) {
		if rt.Pattern == "/providers/{alias}/chat" {
			h = rt.Handler
		}
	}
	run := func(body string) (string, error) {
		r := httptest.NewRequest("POST", "/providers/llm/chat?app=app", strings.NewReader(body))
		r.SetPathValue("alias", "llm")
		r.Header.Set("Idempotency-Key", "key")
		r = r.WithContext(httpx.WithActor(r.Context(), &httpx.Actor{Kind: httpx.ActorAdmin, ID: "admin", Scopes: []string{"dev"}}))
		w := httptest.NewRecorder()
		err := h(w, r)
		return w.Body.String(), err
	}
	first, err := run(`{"messages":[]}`)
	if err != nil {
		t.Fatal(err)
	}
	second, err := run(`{"messages":[]}`)
	if err != nil || first != second || transport.count != 1 {
		t.Fatalf("replay %q %q %d %v", first, second, transport.count, err)
	}
	_, err = run(`{"messages":[{"role":"user","content":"x"}]}`)
	if p, ok := err.(*httpx.Problem); !ok || p.Code != httpx.CodeConflict || transport.count != 1 {
		t.Fatalf("conflict %v calls %d", err, transport.count)
	}
}
