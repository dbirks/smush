package providers

// Opt-in real endpoint test for the provider adapters (SMUSH_IMPLEMENTATION_SPEC.md §18, line 571:
// "In CI disable external provider calls; opt-in real endpoint tests use owner's protected
// settings"). Everything about the endpoint comes from the environment, which the owner populates
// from their own protected settings; CI never sets SMUSH_LIVE_PROVIDER, so this test always skips in
// automation and no mocked run is ever reported as a real-provider result. See
// docs/PROVIDERS-LIVE-TEST.md for the owner command.

import (
	"bytes"
	"context"
	"encoding/binary"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/connections"
	"github.com/dbirks/smush/internal/testutil"
)

// liveEnv lists, in one place, every environment variable this test reads.
const liveEnv = "SMUSH_LIVE_LLM_URL, SMUSH_LIVE_LLM_MODEL, SMUSH_LIVE_API_KEY and optionally SMUSH_LIVE_STT_URL"

// liveSkip is the single skip message; it names variables only, never values.
var liveSkip = "opt-in real provider test: set SMUSH_LIVE_PROVIDER=1 plus " + liveEnv +
	" (see docs/PROVIDERS-LIVE-TEST.md). CI never sets these, so a result is recorded only when the owner runs it."

// TestLiveProvider performs one tiny chat completion against the owner's configured OpenAI-compatible
// LLM endpoint and, when SMUSH_LIVE_STT_URL is set, one transcription of a generated one-second silent
// WAV against the STT endpoint. The API key is read once from the environment and is never written into
// a log line, an error string or a report.
func TestLiveProvider(t *testing.T) {
	if os.Getenv("SMUSH_LIVE_PROVIDER") != "1" {
		t.Skip(liveSkip)
	}
	llmURL, sttURL := os.Getenv("SMUSH_LIVE_LLM_URL"), os.Getenv("SMUSH_LIVE_STT_URL")
	model, key := os.Getenv("SMUSH_LIVE_LLM_MODEL"), os.Getenv("SMUSH_LIVE_API_KEY")
	if llmURL == "" || model == "" || key == "" {
		t.Fatalf("SMUSH_LIVE_PROVIDER=1 requires SMUSH_LIVE_LLM_URL, SMUSH_LIVE_LLM_MODEL and SMUSH_LIVE_API_KEY to be set (SMUSH_LIVE_STT_URL is optional)")
	}
	if strings.Contains(llmURL, key) || strings.Contains(sttURL, key) || strings.Contains(model, key) {
		t.Fatal("credential-looking value passed in a non-key variable; refusing to run")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	reg := NewRegistry(testutil.DB(t), nil)
	s := &Service{Reg: reg, Secrets: liveResolver{key: key}, HTTP: liveClient}

	upsertLive(t, reg, ctx, Provider{Alias: "live-llm", Kind: "llm", Driver: "openai", BaseURL: llmURL, Model: model, SecretName: "live-api-key", Options: liveOptions()}, key)
	// No key material in the request text, and none in any t.Log below.
	res, err := s.Chat(ctx, "live-llm", ChatRequest{
		Messages:  []Message{{Role: "user", Content: "Reply with exactly the word: ok"}},
		MaxTokens: 16,
	})
	if err != nil {
		t.Fatalf("live chat call failed: %s", redactLive(err.Error(), key))
	}
	if res.Content == "" {
		t.Errorf("live chat call returned empty content (model=%q finishReason=%q): some reasoning models put the visible answer elsewhere; verify the endpoint manually before recording a result", res.Model, res.FinishReason)
	}
	t.Logf("chat: endpoint=%s model=%q contentChars=%d finishReason=%q usage=%v",
		sanitizeLive(llmURL), firstNonEmptyLive(res.Model, model), len(res.Content), res.FinishReason, res.Usage)

	if sttURL == "" {
		t.Log("SMUSH_LIVE_STT_URL not set: skipped the live STT call")
		return
	}
	upsertLive(t, reg, ctx, Provider{Alias: "live-stt", Kind: "stt", Driver: "openai", BaseURL: sttURL, Model: model, SecretName: "live-api-key", Options: liveOptions()}, key)
	wav := silentWAVLive(1000)
	tr, err := s.Transcribe(ctx, "live-stt", TranscribeRequest{
		Audio: bytes.NewReader(wav), Filename: "silence.wav", MediaType: "audio/wav", Bytes: int64(len(wav)),
	})
	if err != nil {
		t.Fatalf("live STT call failed: %s", redactLive(err.Error(), key))
	}
	// Silence legitimately transcribes to an empty string; what is under test is that the multipart
	// request round-trips and the response parses.
	t.Logf("stt: endpoint=%s model=%q bytes=%d durationMs=%d transcriptChars=%d",
		sanitizeLive(sttURL), model, len(wav), tr.DurationMs, len(tr.Text))
}

// liveResolver hands out the single environment-supplied key for any secret name; the registry rows
// reference it by an opaque name so the key never appears in a stored row or an API listing.
type liveResolver struct{ key string }

func (r liveResolver) Resolve(context.Context, string) ([]byte, error) { return []byte(r.key), nil }

// liveClient returns a client using the production SSRF-safe transport with the operator private-access
// opt-in widened to 0.0.0.0/0 and ::/0, so an owner endpoint on a LAN, CGNAT or loopback address is
// reachable from the owner's own machine. The always-denied classes (cloud instance metadata, link-local,
// multicast, unspecified, 6to4) stay refused; proxy inheritance stays off.
func liveClient(Provider) *http.Client {
	return &http.Client{Transport: connections.SafeTransport(&connections.Connection{
		AllowPrivate: true,
		AllowedCIDRs: []string{"0.0.0.0/0", "::/0"},
	})}
}

// liveOptions opts the row into private transport so a plain-http LAN endpoint is registrable; an https
// public endpoint never needs it, and checkSecretTransport still refuses http to a non-private host.
func liveOptions() map[string]any { return map[string]any{"allowPrivate": true} }

func upsertLive(t *testing.T, reg *Registry, ctx context.Context, p Provider, key string) {
	t.Helper()
	if e := reg.Upsert(ctx, p); e != nil {
		t.Fatalf("register %s provider: %s", p.Kind, redactLive(e.Error(), key))
	}
}

// redactLive scrubs the key from a message in case a wrapped provider error ever echoed it.
func redactLive(s, key string) string {
	if key != "" {
		s = strings.ReplaceAll(s, key, "[REDACTED]")
	}
	return s
}

// sanitizeLive reduces a base URL to scheme://host[:port], dropping any userinfo, path, query or fragment,
// so a value that accidentally carried a credential can never be echoed into a log or a failure message.
func sanitizeLive(raw string) string {
	u, e := url.Parse(strings.TrimSpace(raw))
	if e != nil || u.Host == "" || u.Scheme != "http" && u.Scheme != "https" {
		return "<unusable endpoint>"
	}
	return u.Scheme + "://" + u.Host
}

func firstNonEmptyLive(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return "?"
}

// silentWAVLive renders a valid PCM16 mono WAV of the given length in milliseconds containing digital
// silence. It is generated, not a fixture, so the test carries no binary assets and the byte count the
// service validates always matches the payload.
func silentWAVLive(ms int) []byte {
	const rate, bits = 16000, 16
	samples := rate * ms / 1000
	data := make([]byte, samples*bits/8)
	buf := new(bytes.Buffer)
	_ = binary.Write(buf, binary.LittleEndian, []byte("RIFF"))
	_ = binary.Write(buf, binary.LittleEndian, uint32(36+len(data)))
	_ = binary.Write(buf, binary.LittleEndian, []byte("WAVE"))
	_ = binary.Write(buf, binary.LittleEndian, []byte("fmt "))
	_ = binary.Write(buf, binary.LittleEndian, uint32(16))
	_ = binary.Write(buf, binary.LittleEndian, uint16(1)) // PCM
	_ = binary.Write(buf, binary.LittleEndian, uint16(1)) // mono
	_ = binary.Write(buf, binary.LittleEndian, uint32(rate))
	_ = binary.Write(buf, binary.LittleEndian, uint32(rate*bits/8))
	_ = binary.Write(buf, binary.LittleEndian, uint16(bits/8))
	_ = binary.Write(buf, binary.LittleEndian, uint16(bits))
	_ = binary.Write(buf, binary.LittleEndian, []byte("data"))
	_ = binary.Write(buf, binary.LittleEndian, uint32(len(data)))
	buf.Write(data)
	return buf.Bytes()
}
