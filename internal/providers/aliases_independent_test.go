package providers

// Independence of the two provider aliases (AC-12 / M4-R versioned configuration): an STT alias and an
// LLM alias pointed at two *different* backends must never share state. TestAdapters registers both kinds
// against one server, so it cannot show this; here every request is recorded per server, each server
// expects its own credential, and re-pointing one alias is proven not to move the other.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/dbirks/smush/internal/testutil"
)

// chatPath and sttPath are the OpenAI-compatible endpoints the service calls for each kind.
const (
	chatPath = "/v1/chat/completions"
	sttPath  = "/v1/audio/transcriptions"
)

// recorder is a stub OpenAI-compatible endpoint that answers exactly one kind of call and records what it
// received, so a test can prove which server a given alias hit.
type recorder struct {
	name     string
	wantAuth string                      // Authorization header this endpoint alone accepts
	serve    string                      // path this endpoint is willing to answer
	body     func(content string) string // response body for serve
	resp     string                      // current content returned by body

	mu      sync.Mutex
	hits    []string
	unknown []string
	auths   map[string]int
}

func newRecorder(name, wantAuth, serve, content string) (*recorder, *httptest.Server) {
	r := &recorder{name: name, wantAuth: wantAuth, serve: serve, auths: map[string]int{}}
	r.body = func(c string) string {
		switch serve {
		case chatPath:
			b, _ := json.Marshal(map[string]any{"model": "stub", "choices": []map[string]any{
				{"message": map[string]string{"role": "assistant", "content": c}, "finish_reason": "stop"}}})
			return string(b)
		default:
			b, _ := json.Marshal(map[string]any{"text": c, "duration": 1.0})
			return string(b)
		}
	}
	r.resp = content
	srv := httptest.NewServer(http.HandlerFunc(r.handle))
	return r, srv
}

func (r *recorder) handle(w http.ResponseWriter, req *http.Request) {
	r.mu.Lock()
	auth := req.Header.Get("Authorization")
	r.auths[auth]++
	if req.URL.Path != r.serve {
		r.unknown = append(r.unknown, req.Method+" "+req.URL.Path)
		r.mu.Unlock()
		http.Error(w, "unexpected endpoint for "+r.name, http.StatusNotFound)
		return
	}
	if auth != r.wantAuth {
		r.unknown = append(r.unknown, "bad credential")
		r.mu.Unlock()
		http.Error(w, "unexpected credential", http.StatusUnauthorized)
		return
	}
	if r.serve == sttPath {
		if e := req.ParseMultipartForm(1 << 20); e != nil {
			r.unknown = append(r.unknown, "multipart: "+e.Error())
		} else if f, _, e := req.FormFile("file"); e != nil {
			r.unknown = append(r.unknown, "audio part: "+e.Error())
		} else {
			b, _ := io.ReadAll(f)
			f.Close()
			r.hits = append(r.hits, fmt.Sprintf("%s model=%s bytes=%d", r.serve, req.FormValue("model"), len(b)))
		}
	} else {
		r.hits = append(r.hits, r.serve)
	}
	content := r.resp
	r.mu.Unlock()
	_, _ = io.WriteString(w, r.body(content))
}

func (r *recorder) setContent(c string) {
	r.mu.Lock()
	r.resp = c
	r.mu.Unlock()
}

// counts reports how many requests this endpoint answered, and how many it refused.
func (r *recorder) counts() (hits int, refused []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.hits), append([]string(nil), r.unknown...)
}

// seenAuths reports the distinct Authorization header values the endpoint accepted.
func (r *recorder) seenAuths() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, 0, len(r.auths))
	for k := range r.auths {
		out = append(out, k)
	}
	return out
}

// keyedResolver serves distinct fake credentials per secret name; an unknown name is an error, so a
// cross-wired alias would surface as a failed call rather than silently sharing one credential.
type keyedResolver map[string]string

func (k keyedResolver) Resolve(_ context.Context, name string) ([]byte, error) {
	if v, ok := k[name]; ok {
		return []byte(v), nil
	}
	return nil, fmt.Errorf("unknown secret %q", name)
}

// clientRouter hands Service.HTTP the client of whichever httptest server a provider row currently
// points at, which is itself derived from the alias row rather than from any shared state.
type clientRouter struct {
	mu      sync.Mutex
	clients map[string]*http.Client
}

func (c *clientRouter) add(srv *httptest.Server) {
	c.mu.Lock()
	c.clients[srv.URL] = srv.Client()
	c.mu.Unlock()
}

func (c *clientRouter) client(p Provider) *http.Client {
	c.mu.Lock()
	defer c.mu.Unlock()
	for base, cl := range c.clients {
		if strings.HasPrefix(p.BaseURL, base) {
			return cl
		}
	}
	return nil
}

func TestProviderAliasesAreIndependent(t *testing.T) {
	ctx := context.Background()
	reg := NewRegistry(testutil.DB(t), nil)
	chat1, srvChat1 := newRecorder("chat-1", "Bearer chat-secret-value", chatPath, "chat-from-1")
	stt1, srvStt1 := newRecorder("stt-1", "Bearer stt-secret-value", sttPath, "stt-from-1")
	chat2, srvChat2 := newRecorder("chat-2", "Bearer chat-secret-value", chatPath, "chat-from-2")
	stt2, srvStt2 := newRecorder("stt-2", "Bearer stt-secret-value", sttPath, "stt-from-2")
	for _, s := range []*httptest.Server{srvChat1, srvStt1, srvChat2, srvStt2} {
		defer s.Close()
	}
	router := &clientRouter{clients: map[string]*http.Client{}}
	for _, s := range []*httptest.Server{srvChat1, srvStt1, srvChat2, srvStt2} {
		router.add(s)
	}
	s := &Service{
		Reg:     reg,
		Secrets: keyedResolver{"chat-secret": "chat-secret-value", "stt-secret": "stt-secret-value"},
		HTTP:    router.client,
	}
	up := func(alias, kind, baseURL, model, secret string) {
		t.Helper()
		if e := reg.Upsert(ctx, Provider{Alias: alias, Kind: kind, Driver: "openai", BaseURL: baseURL, Model: model,
			SecretName: secret, Options: loopbackOpts}); e != nil {
			t.Fatalf("upsert %s: %v", alias, e)
		}
	}
	up("llm", "llm", srvChat1.URL, "chat-model", "chat-secret")
	up("stt", "stt", srvStt1.URL, "stt-model", "stt-secret")

	audio := func() TranscribeRequest {
		body := "fake-audio-bytes"
		return TranscribeRequest{Audio: strings.NewReader(body), Filename: "clip.wav", MediaType: "audio/wav", Bytes: int64(len(body))}
	}
	chat := func() (*ChatResult, error) {
		return s.Chat(ctx, "llm", ChatRequest{Messages: []Message{{Role: "user", Content: "hi"}}})
	}
	stt := func() (*TranscribeResult, error) { return s.Transcribe(ctx, "stt", audio()) }

	// 1. Each alias talks only to its own server, with its own credential.
	v, e := chat()
	if e != nil || v.Content != "chat-from-1" || v.Model != "stub" {
		t.Fatalf("chat via llm alias: %+v %v", v, e)
	}
	tr, e := stt()
	if e != nil || tr.Text != "stt-from-1" || tr.DurationMs != 1000 {
		t.Fatalf("transcribe via stt alias: %+v %v", tr, e)
	}
	assertOnlyHit(t, chat1, 1, 0)
	assertOnlyHit(t, stt1, 1, 0)
	assertUntouched(t, chat2, stt2)
	if got := chat1.seenAuths(); len(got) != 1 || got[0] != "Bearer chat-secret-value" {
		t.Errorf("LLM endpoint saw credentials %v, want only its own", got)
	}
	if got := stt1.seenAuths(); len(got) != 1 || got[0] != "Bearer stt-secret-value" {
		t.Errorf("STT endpoint saw credentials %v, want only its own", got)
	}

	// 2. A kind mismatch is refused on both aliases, in both directions.
	if _, e := s.Chat(ctx, "stt", ChatRequest{Messages: []Message{{Role: "user", Content: "hi"}}}); e == nil || !strings.Contains(e.Error(), "not an LLM") {
		t.Errorf("Chat on the STT alias: %v, want a 'not an LLM' rejection", e)
	}
	if _, e := s.Transcribe(ctx, "llm", audio()); e == nil || !strings.Contains(e.Error(), "not STT") {
		t.Errorf("Transcribe on the LLM alias: %v, want a 'not STT' rejection", e)
	}
	assertOnlyHit(t, chat1, 1, 0)
	assertOnlyHit(t, stt1, 1, 0)
	assertUntouched(t, chat2, stt2)

	// 3. Re-pointing the LLM alias changes the LLM path only.
	up("llm", "llm", srvChat2.URL, "chat-model-b", "chat-secret")
	if v, e = chat(); e != nil || v.Content != "chat-from-2" {
		t.Fatalf("chat after moving the llm alias: %+v %v", v, e)
	}
	if tr, e = stt(); e != nil || tr.Text != "stt-from-1" {
		t.Fatalf("stt after moving the llm alias: %+v %v", tr, e)
	}
	assertOnlyHit(t, chat1, 1, 0) // the old LLM server got nothing more
	assertOnlyHit(t, chat2, 1, 0) // the new LLM server got exactly the one call
	assertOnlyHit(t, stt1, 2, 0)  // STT still lands on its own server

	// 4. Re-pointing the STT alias leaves the LLM alias where it was.
	up("stt", "stt", srvStt2.URL, "stt-model-b", "stt-secret")
	if tr, e = stt(); e != nil || tr.Text != "stt-from-2" {
		t.Fatalf("stt after moving the stt alias: %+v %v", tr, e)
	}
	if v, e = chat(); e != nil || v.Content != "chat-from-2" {
		t.Fatalf("chat after moving the stt alias: %+v %v", v, e)
	}
	assertOnlyHit(t, stt1, 2, 0) // STT server 1 received nothing after step 3
	assertOnlyHit(t, stt2, 1, 0)
	assertOnlyHit(t, chat2, 2, 0)

	// 5. The two rows are separately addressable: model and content can move on one alias alone.
	chat2.setContent("chat-from-2-renamed")
	up("llm", "llm", srvChat2.URL, "chat-model-c", "chat-secret")
	if v, e = chat(); e != nil || v.Content != "chat-from-2-renamed" {
		t.Fatalf("chat after editing only the llm alias: %+v %v", v, e)
	}
	if tr, e = stt(); e != nil || tr.Text != "stt-from-2" {
		t.Fatalf("stt after editing only the llm alias: %+v %v", tr, e)
	}

	// 6. Deleting the STT alias leaves the LLM alias fully usable, and vice versa.
	if e := reg.Delete(ctx, "stt"); e != nil {
		t.Fatalf("delete stt: %v", e)
	}
	if _, e = s.Transcribe(ctx, "stt", audio()); e == nil {
		t.Error("deleted stt alias still served a transcription")
	}
	if v, e = chat(); e != nil || v.Content != "chat-from-2-renamed" {
		t.Fatalf("chat after deleting the stt alias: %+v %v", v, e)
	}
	if e := reg.Delete(ctx, "llm"); e != nil {
		t.Fatalf("delete llm: %v", e)
	}
	if _, e = chat(); e == nil {
		t.Error("deleted llm alias still served a chat completion")
	}
	// Nothing was ever routed to an endpoint that did not own the call.
	for _, r := range []*recorder{chat1, stt1, chat2, stt2} {
		if _, refused := r.counts(); len(refused) != 0 {
			t.Errorf("%s refused requests: %v", r.name, refused)
		}
	}
}

func assertOnlyHit(t *testing.T, r *recorder, wantHits, wantRefused int) {
	t.Helper()
	hits, refused := r.counts()
	if hits != wantHits || len(refused) != wantRefused {
		t.Fatalf("%s: %d answered requests (%v), %d refused (%v); want %d/%d", r.name, hits, r.hitsSnapshot(), len(refused), refused, wantHits, wantRefused)
	}
}

func (r *recorder) hitsSnapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.hits...)
}

func assertUntouched(t *testing.T, rs ...*recorder) {
	t.Helper()
	for _, r := range rs {
		assertOnlyHit(t, r, 0, 0)
	}
}
