package providers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"mime/multipart"
	"net/http"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/dbirks/smush/internal/connections"
	"github.com/dbirks/smush/internal/httpx"
)

type SecretResolver interface {
	Resolve(context.Context, string) ([]byte, error)
}
type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}
type ChatRequest struct {
	Messages    []Message `json:"messages"`
	MaxTokens   int       `json:"maxTokens,omitempty"`
	Temperature *float64  `json:"temperature,omitempty"`
}
type ChatResult struct {
	Content      string         `json:"content"`
	Model        string         `json:"model"`
	FinishReason string         `json:"finishReason"`
	Usage        map[string]int `json:"usage,omitempty"`
}
type TranscribeRequest struct {
	Audio               io.Reader
	Filename, MediaType string
	Bytes               int64
	Language            string
}
type TranscribeResult struct {
	Text       string `json:"text"`
	DurationMs int    `json:"durationMs"`
}
type Service struct {
	Reg     *Registry
	Secrets SecretResolver
	HTTP    func(Provider) *http.Client
	Log     *slog.Logger
}

func (s *Service) client(p Provider, timeout time.Duration) *http.Client {
	var c http.Client
	var configured *http.Client
	if s.HTTP != nil {
		configured = s.HTTP(p)
	}
	if configured != nil {
		c = *configured
	} else {
		allow, _ := p.Options["allowPrivate"].(bool)
		c.Transport = connections.SafeTransport(&connections.Connection{AllowPrivate: allow})
	}
	c.Timeout = timeout
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &c
}
func timeout(p Provider, def time.Duration) time.Duration {
	if n, ok := p.Options["timeoutMs"].(float64); ok && n > 0 && n <= 3600000 {
		return time.Duration(n) * time.Millisecond
	}
	return def
}
func (s *Service) request(ctx context.Context, p Provider, method, path, contentType string, body io.Reader, def time.Duration) ([]byte, error) {
	base, e := normalizeBaseURL(p.BaseURL)
	if e != nil {
		return nil, e
	}
	// Enforced again at request time (M1-R-017): rows written before the policy existed, or rows
	// edited directly in the database, must still never carry a Vault secret over plaintext http.
	if e = checkSecretTransport(base, p.SecretName, p.Options, httpx.CodeDenied); e != nil {
		return nil, e
	}
	req, e := http.NewRequestWithContext(ctx, method, base+path, body)
	if e != nil {
		return nil, httpx.Errorf(httpx.CodeInvalidArgument, "invalid provider request")
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if p.SecretName != "" {
		if s.Secrets == nil {
			return nil, httpx.Errorf(httpx.CodeUnavailable, "provider credentials unavailable")
		}
		secret, e := s.Secrets.Resolve(ctx, p.SecretName)
		if e != nil {
			return nil, httpx.Errorf(httpx.CodeUnavailable, "provider credentials unavailable")
		}
		req.Header.Set("Authorization", "Bearer "+string(secret))
	}
	resp, e := s.client(p, timeout(p, def)).Do(req)
	if e != nil {
		if errors.Is(e, context.DeadlineExceeded) {
			return nil, httpx.Errorf(httpx.CodeTimeout, "provider request timed out")
		}
		return nil, httpx.Errorf(httpx.CodeUnavailable, "provider request failed")
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == 401 || resp.StatusCode == 403:
		return nil, &httpx.Problem{Code: httpx.CodeUnavailable, Message: "provider rejected credentials"}
	case resp.StatusCode == 429:
		return nil, &httpx.Problem{Code: httpx.CodeQuota, Message: "provider quota exceeded", Retryable: true}
	case resp.StatusCode >= 500:
		return nil, httpx.Errorf(httpx.CodeUnavailable, "provider unavailable")
	case resp.StatusCode < 200 || resp.StatusCode >= 300:
		return nil, httpx.Errorf(httpx.CodeUnavailable, "provider request rejected")
	}
	b, e := io.ReadAll(io.LimitReader(resp.Body, 1048577))
	if e != nil {
		return nil, httpx.Errorf(httpx.CodeUnavailable, "invalid provider response")
	}
	if len(b) > 1048576 {
		return nil, httpx.Errorf(httpx.CodeQuota, "provider response too large")
	}
	return b, nil
}
func (s *Service) Chat(ctx context.Context, alias string, r ChatRequest) (*ChatResult, error) {
	p, e := s.Reg.Get(ctx, alias)
	if e != nil {
		return nil, e
	}
	if p.Kind != "llm" {
		return nil, httpx.Errorf(httpx.CodeInvalidArgument, "provider is not an LLM")
	}
	if p.Driver == "fake" {
		content := ""
		for _, m := range r.Messages {
			if m.Role == "user" {
				content = m.Content
			}
		}
		v := []rune(content)
		if len(v) > 200 {
			content = string(v[:200])
		}
		return &ChatResult{Content: "echo: " + content, Model: p.Model, FinishReason: "stop"}, nil
	}
	payload := map[string]any{"model": p.Model, "messages": r.Messages, "stream": false}
	if r.MaxTokens != 0 {
		payload["max_tokens"] = r.MaxTokens
	}
	if r.Temperature != nil {
		payload["temperature"] = *r.Temperature
	}
	b, e := json.Marshal(payload)
	if e != nil {
		return nil, httpx.Errorf(httpx.CodeInvalidArgument, "invalid chat request")
	}
	b, e = s.request(ctx, p, "POST", "/chat/completions", "application/json", bytes.NewReader(b), 60*time.Second)
	if e != nil {
		return nil, e
	}
	var out struct {
		Model   string `json:"model"`
		Choices []struct {
			Message Message `json:"message"`
			Finish  string  `json:"finish_reason"`
		} `json:"choices"`
		Usage map[string]int `json:"usage"`
	}
	if json.Unmarshal(b, &out) != nil || len(out.Choices) == 0 {
		return nil, httpx.Errorf(httpx.CodeUnavailable, "invalid provider response")
	}
	return &ChatResult{out.Choices[0].Message.Content, out.Model, out.Choices[0].Finish, out.Usage}, nil
}
func (s *Service) Transcribe(ctx context.Context, alias string, r TranscribeRequest) (*TranscribeResult, error) {
	p, e := s.Reg.Get(ctx, alias)
	if e != nil {
		return nil, e
	}
	if p.Kind != "stt" {
		return nil, httpx.Errorf(httpx.CodeInvalidArgument, "provider is not STT")
	}
	types := map[string][]string{".m4a": {"audio/mp4", "audio/x-m4a"}, ".mp3": {"audio/mpeg"}, ".wav": {"audio/wav", "audio/x-wav"}, ".webm": {"audio/webm"}, ".ogg": {"audio/ogg"}, ".flac": {"audio/flac", "audio/x-flac"}}
	mt, _, _ := mime.ParseMediaType(r.MediaType)
	valid := false
	for _, v := range types[strings.ToLower(filepath.Ext(r.Filename))] {
		if mt == v {
			valid = true
		}
	}
	if !valid || r.Audio == nil || r.Bytes < 0 || r.Bytes > 10<<20 {
		return nil, httpx.Errorf(httpx.CodeInvalidArgument, "invalid audio format or size")
	}
	audio, e := io.ReadAll(io.LimitReader(r.Audio, (10<<20)+1))
	if e != nil || len(audio) > 10<<20 {
		return nil, httpx.Errorf(httpx.CodeInvalidArgument, "audio too large or unreadable")
	}
	if p.Driver == "fake" {
		text, _ := p.Options["fixedText"].(string)
		if text == "" {
			text = fmt.Sprintf("fake transcript (%d bytes)", len(audio))
		}
		return &TranscribeResult{Text: text}, nil
	}
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	part, e := w.CreateFormFile("file", filepath.Base(r.Filename))
	if e != nil {
		return nil, e
	}
	_, _ = part.Write(audio)
	_ = w.WriteField("model", p.Model)
	if r.Language != "" {
		_ = w.WriteField("language", r.Language)
	}
	_ = w.Close()
	b, e := s.request(ctx, p, "POST", "/audio/transcriptions", w.FormDataContentType(), &buf, 120*time.Second)
	if e != nil {
		return nil, e
	}
	var out struct {
		Text     string  `json:"text"`
		Duration float64 `json:"duration"`
	}
	if json.Unmarshal(b, &out) != nil || !utf8.ValidString(out.Text) {
		return nil, httpx.Errorf(httpx.CodeUnavailable, "invalid provider response")
	}
	return &TranscribeResult{out.Text, int(out.Duration * 1000)}, nil
}
func (s *Service) Probe(ctx context.Context, alias string) (map[string]any, error) {
	p, e := s.Reg.Get(ctx, alias)
	if e != nil {
		return nil, e
	}
	if p.Driver == "fake" {
		return map[string]any{"reachable": true, "chat": p.Kind == "llm", "transcription": p.Kind == "stt"}, nil
	}
	if p.Kind != "llm" {
		return map[string]any{"reachable": false, "transcription": nil}, nil
	}
	_, e = s.request(ctx, p, "GET", "/models", "", nil, 60*time.Second)
	if e != nil {
		return nil, e
	}
	return map[string]any{"reachable": true, "chat": nil, "streaming": nil, "toolCalls": nil}, nil
}
