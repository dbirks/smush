package providers

// Second coverage pass for internal/providers, part 3: the routes (admin storage failures, the two
// capability-gated proxy routes) and the transcription and probe adapters. See coverage2_test.go for
// the registry itself and coverage3_test.go for the outbound request path.

import (
	"bytes"
	"context"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/dbirks/smush/internal/httpx"
)

// TestTranscribeValidation is the STT audio constraint matrix of V-03: extension and declared media
// type must agree, the payload must be readable, and the size ceiling is enforced before anything is
// sent to the provider.
func TestTranscribeValidation(t *testing.T) {
	ctx := context.Background()
	s, _ := cov3Stt(t, Provider{Alias: "stt", Kind: "stt", Driver: "fake", Model: "m"})
	llm := cov3LLM(t, Provider{Alias: "llm", Kind: "llm", Driver: "fake", Model: "m"})
	for _, tc := range []struct {
		name  string
		alias string
		req   TranscribeRequest
		code  string
	}{
		{"unknown alias", "ghost", TranscribeRequest{Audio: strings.NewReader("x"), Filename: "a.wav", MediaType: "audio/wav", Bytes: 1}, httpx.CodeNotFound},
		{"wrong kind", "llm", TranscribeRequest{Audio: strings.NewReader("x"), Filename: "a.wav", MediaType: "audio/wav", Bytes: 1}, httpx.CodeInvalidArgument},
		{"missing audio", "stt", TranscribeRequest{Filename: "a.wav", MediaType: "audio/wav", Bytes: 1}, httpx.CodeInvalidArgument},
		{"unsupported extension", "stt", TranscribeRequest{Audio: strings.NewReader("x"), Filename: "a.txt", MediaType: "text/plain", Bytes: 1}, httpx.CodeInvalidArgument},
		{"no extension", "stt", TranscribeRequest{Audio: strings.NewReader("x"), Filename: "audiofile", MediaType: "audio/wav", Bytes: 1}, httpx.CodeInvalidArgument},
		{"media type disagrees with the extension", "stt", TranscribeRequest{Audio: strings.NewReader("x"), Filename: "a.wav", MediaType: "audio/mpeg", Bytes: 1}, httpx.CodeInvalidArgument},
		{"media type missing", "stt", TranscribeRequest{Audio: strings.NewReader("x"), Filename: "a.wav", Bytes: 1}, httpx.CodeInvalidArgument},
		{"media type with parameters is understood", "stt", TranscribeRequest{Audio: strings.NewReader("x"), Filename: "a.wav", MediaType: "AUDIO/WAV; charset=binary", Bytes: 1}, ""},
		// The parameters and the case of the declared type must not confuse the comparison.

		{"negative declared size", "stt", TranscribeRequest{Audio: strings.NewReader("x"), Filename: "a.wav", MediaType: "audio/wav", Bytes: -1}, httpx.CodeInvalidArgument},
		{"declared size above the ceiling", "stt", TranscribeRequest{Audio: strings.NewReader("x"), Filename: "a.wav", MediaType: "audio/wav", Bytes: (10 << 20) + 1}, httpx.CodeInvalidArgument},
		{"unreadable audio", "stt", TranscribeRequest{Audio: cov3ReadFailer{}, Filename: "a.wav", MediaType: "audio/wav", Bytes: 10}, httpx.CodeInvalidArgument},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc := s
			if tc.alias == "llm" {
				svc = llm
			}
			_, err := svc.Transcribe(ctx, tc.alias, tc.req)
			if tc.code == "" {
				if err != nil {
					t.Fatalf("valid upload rejected: %v", err)
				}
				return
			}
			if code(t, err) != tc.code {
				t.Fatalf("want %s, got %v", tc.code, err)
			}
		})
	}
	// Every documented container type is accepted with its canonical and alias media types, in
	// upper or lower case, and the declared size may be as large as the ceiling.
	for _, tc := range []struct{ file, media string }{
		{"a.m4a", "audio/mp4"}, {"a.m4a", "audio/x-m4a"}, {"a.mp3", "audio/mpeg"}, {"a.wav", "audio/wav"},
		{"a.wav", "audio/x-wav"}, {"a.webm", "audio/webm"}, {"a.ogg", "audio/ogg"}, {"a.flac", "audio/flac"},
		{"a.flac", "audio/x-flac"}, {"A.WAV", "audio/wav"}, {"a.WaV", "audio/WAV"},
	} {
		if _, err := s.Transcribe(ctx, "stt", TranscribeRequest{Audio: strings.NewReader("payload"), Filename: tc.file, MediaType: tc.media, Bytes: 7}); err != nil {
			t.Errorf("%s/%s rejected: %v", tc.file, tc.media, err)
		}
	}
	// A sibling container is not interchangeable: an m4a body labelled as a wav is refused.
	if _, err := s.Transcribe(ctx, "stt", TranscribeRequest{Audio: strings.NewReader("payload"), Filename: "a.m4a", MediaType: "audio/wav", Bytes: 7}); code(t, err) != httpx.CodeInvalidArgument {
		t.Fatalf("extension/media mismatch accepted: %v", err)
	}
}

func TestTranscribeFakeDriver(t *testing.T) {
	ctx := context.Background()
	s, _ := cov3Stt(t, Provider{Alias: "stt", Kind: "stt", Driver: "fake", Model: "m"})
	if err := s.Reg.Upsert(ctx, Provider{Alias: "fixed", Kind: "stt", Driver: "fake", Model: "m", Options: map[string]any{"fixedText": " scripted "}}); err != nil {
		t.Fatal(err)
	}
	if err := s.Reg.Upsert(ctx, Provider{Alias: "blank", Kind: "stt", Driver: "fake", Model: "m", Options: map[string]any{"fixedText": ""}}); err != nil {
		t.Fatal(err)
	}
	v, err := s.Transcribe(ctx, "stt", TranscribeRequest{Audio: strings.NewReader("12345"), Filename: "a.wav", MediaType: "audio/wav", Bytes: 5})
	if err != nil || v.Text != "fake transcript (5 bytes)" || v.DurationMs != 0 {
		t.Fatalf("fake transcript: %+v %v", v, err)
	}
	// A configured fixed text is returned verbatim, whatever the payload was.
	if v, err = s.Transcribe(ctx, "fixed", TranscribeRequest{Audio: strings.NewReader("x"), Filename: "a.mp3", MediaType: "audio/mpeg", Bytes: 1}); err != nil || v.Text != " scripted " {
		t.Fatalf("fixed text: %+v %v", v, err)
	}
	// An empty fixedText falls back to the generated line, as does an empty upload.
	if v, err = s.Transcribe(ctx, "blank", TranscribeRequest{Audio: strings.NewReader("abcd"), Filename: "a.wav", MediaType: "audio/wav", Bytes: 4}); err != nil || v.Text != "fake transcript (4 bytes)" {
		t.Fatalf("blank fixed text: %+v %v", v, err)
	}
	if v, err = s.Transcribe(ctx, "stt", TranscribeRequest{Audio: strings.NewReader(""), Filename: "a.wav", MediaType: "audio/wav", Bytes: 0}); err != nil || v.Text != "fake transcript (0 bytes)" {
		t.Fatalf("empty upload: %+v %v", v, err)
	}
	// The fake driver performs no I/O, so a broken reader is still read-and-rejected: the failure is
	// reported rather than the payload being ignored.
	if _, err := s.Transcribe(ctx, "stt", TranscribeRequest{Audio: cov3ReadFailer{}, Filename: "a.wav", MediaType: "audio/wav", Bytes: 1}); code(t, err) != httpx.CodeInvalidArgument {
		t.Fatalf("unreadable audio: %v", err)
	}
}

// TestTranscribeOpenAIDriver pins the multipart upload the STT adapter performs.
func TestTranscribeOpenAIDriver(t *testing.T) {
	ctx := context.Background()
	var form url.Values
	var fileName string
	var partBytes int
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.Method+" "+r.URL.Path)
		if !strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
			t.Errorf("content type %q", r.Header.Get("Content-Type"))
		}
		if e := r.ParseMultipartForm(1 << 20); e != nil {
			t.Error(e)
			return
		}
		form = r.PostForm
		f, h, e := r.FormFile("file")
		if e != nil {
			t.Error(e)
			return
		}
		defer f.Close()
		fileName = h.Filename
		b, _ := io.ReadAll(f)
		partBytes = len(b)
		io.WriteString(w, `{"text":"hello","duration":1.5}`)
	}))
	defer srv.Close()
	s, _ := cov3Stt(t, Provider{Alias: "stt", Kind: "stt", Driver: "openai", BaseURL: srv.URL, Model: "whisper"})
	s.HTTP = func(Provider) *http.Client { return srv.Client() }
	v, err := s.Transcribe(ctx, "stt", TranscribeRequest{Audio: strings.NewReader("audio-payload"), Filename: "clip.wav", MediaType: "audio/wav", Bytes: 13, Language: "de"})
	if err != nil || v.Text != "hello" || v.DurationMs != 1500 {
		t.Fatalf("transcript: %+v %v", v, err)
	}
	if len(paths) != 1 || paths[0] != "POST /v1/audio/transcriptions" {
		t.Fatalf("provider endpoints: %v", paths)
	}
	if form.Get("model") != "whisper" || form.Get("language") != "de" {
		t.Fatalf("form fields: %v", form)
	}
	if partBytes != 13 || fileName != "clip.wav" {
		t.Fatalf("audio part: name=%q bytes=%d", fileName, partBytes)
	}
	// A path in the upload name is reduced to its base before it is forwarded.
	if _, err := s.Transcribe(ctx, "stt", TranscribeRequest{Audio: strings.NewReader("x"), Filename: "../../../etc/passwd.wav", MediaType: "audio/wav", Bytes: 1}); err != nil {
		t.Fatal(err)
	}
	if fileName != "passwd.wav" {
		t.Fatalf("upload name forwarded unbasenamed: %q", fileName)
	}
	// No language means no language field, not an empty one.
	if _, err := s.Transcribe(ctx, "stt", TranscribeRequest{Audio: strings.NewReader("x"), Filename: "a.wav", MediaType: "audio/wav", Bytes: 1}); err != nil {
		t.Fatal(err)
	}
	if _, ok := form["language"]; ok {
		t.Fatalf("empty language field sent: %v", form)
	}
	// Provider failures reuse the shared mapping.
	for _, tc := range []struct {
		name   string
		http   func(Provider) *http.Client
		code   string
		reason string
	}{
		{"malformed json", cov3Client(200, `{`, nil), httpx.CodeUnavailable, "response"},
		{"wrong json type", cov3Client(200, `[]`, nil), httpx.CodeUnavailable, "response"},
		{"service unavailable", cov3Client(503, `x`, nil), httpx.CodeUnavailable, ""},
		{"quota", cov3Client(429, `x`, nil), httpx.CodeQuota, ""},
		{"rejected credentials", cov3Client(401, `x`, nil), httpx.CodeUnavailable, "credential"},
		{"unreadable body", cov3BrokenBody(), httpx.CodeUnavailable, "response"},
	} {
		bad := &Service{Reg: s.Reg, Secrets: resolver{}, HTTP: tc.http}
		_, err := bad.Transcribe(ctx, "stt", TranscribeRequest{Audio: strings.NewReader("x"), Filename: "a.wav", MediaType: "audio/wav", Bytes: 1})
		if code(t, err) != tc.code {
			t.Errorf("%s: %v", tc.name, err)
		}
		if tc.reason != "" && !strings.Contains(err.Error(), tc.reason) {
			t.Errorf("%s: message %q lacks %q", tc.name, err.Error(), tc.reason)
		}
	}
	// A null transcript is not an error: the provider legitimately returns "" for silence.
	quiet := &Service{Reg: s.Reg, HTTP: cov3Client(200, `{"text":null,"duration":0}`, nil)}
	if v, err := quiet.Transcribe(ctx, "stt", TranscribeRequest{Audio: strings.NewReader("x"), Filename: "a.wav", MediaType: "audio/wav", Bytes: 1}); err != nil || v.Text != "" || v.DurationMs != 0 {
		t.Fatalf("silence: %+v %v", v, err)
	}
}

// TestProbeResults pins the probe contract: reachability is measured, and features the probe cannot
// observe are reported as unknown (null), never as assumed.
func TestProbeResults(t *testing.T) {
	ctx := context.Background()
	reg, _ := cov2Registry(t)
	for _, p := range []Provider{{Alias: "fa", Kind: "llm", Driver: "fake", Model: "m"}, {Alias: "fb", Kind: "stt", Driver: "fake", Model: "m"}} {
		if err := reg.Upsert(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	s := &Service{Reg: reg}
	for _, tc := range []struct {
		alias string
		want  map[string]any
	}{
		{"fa", map[string]any{"reachable": true, "chat": true, "transcription": false}},
		{"fb", map[string]any{"reachable": true, "chat": false, "transcription": true}},
	} {
		got, err := s.Probe(ctx, tc.alias)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != len(tc.want) {
			t.Fatalf("%s probe keys: %v", tc.alias, got)
		}
		for k, v := range tc.want {
			if got[k] != v {
				t.Errorf("%s probe[%s]=%v want %v", tc.alias, k, got[k], v)
			}
		}
	}
	// An openai STT alias cannot be probed through the models endpoint, so it reports unreachable
	// without dialling out and without pretending to know about transcription.
	if err := reg.Upsert(ctx, Provider{Alias: "osa", Kind: "stt", Driver: "openai", BaseURL: "https://x.test", Model: "m"}); err != nil {
		t.Fatal(err)
	}
	rt := &cov3DeniedTransport{}
	s.HTTP = func(Provider) *http.Client { return &http.Client{Transport: rt} }
	got, err := s.Probe(ctx, "osa")
	if err != nil || got["reachable"] != false || got["transcription"] != nil || len(got) != 2 {
		t.Fatalf("openai stt probe: %v %v", got, err)
	}
	if atomic.LoadInt32(&rt.calls) != 0 {
		t.Fatal("the probe dialled out for an alias it cannot test")
	}
	// An openai LLM alias probes GET /v1/models and inherits the request path's error mapping.
	if err := reg.Upsert(ctx, Provider{Alias: "oll", Kind: "llm", Driver: "openai", BaseURL: "https://x.test", Model: "m"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Probe(ctx, "oll"); code(t, err) != httpx.CodeUnavailable {
		t.Fatalf("probe over a failing transport: %v", err)
	}
	if _, err := s.Probe(ctx, "oll"); code(t, err) != httpx.CodeUnavailable {
		t.Fatalf("probe of an openai alias without credentials: %v", err)
	}
	var served int32 = 503
	var methods []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		methods = append(methods, r.Method+" "+r.URL.Path)
		w.WriteHeader(int(atomic.LoadInt32(&served)))
	}))
	defer srv.Close()
	if err := reg.Upsert(ctx, Provider{Alias: "osrv", Kind: "llm", Driver: "openai", BaseURL: srv.URL, Model: "m"}); err != nil {
		t.Fatal(err)
	}
	probing := &Service{Reg: reg, HTTP: func(Provider) *http.Client { return srv.Client() }}
	if got, err := probing.Probe(ctx, "osrv"); code(t, err) != httpx.CodeUnavailable {
		t.Fatalf("probe against 503: %v %v", got, err)
	}
	atomic.StoreInt32(&served, 200)
	got, err = probing.Probe(ctx, "osrv")
	if err != nil || got["reachable"] != true || len(got) != 4 {
		t.Fatalf("probe against 200: %v %v", got, err)
	}
	for _, k := range []string{"chat", "streaming", "toolCalls"} {
		if got[k] != nil {
			t.Errorf("the probe claimed %s=%v without evidence", k, got[k])
		}
	}
	if len(methods) != 2 {
		t.Fatalf("probe requests: %v", methods)
	}
	for _, m := range methods {
		if m != "GET /v1/models" {
			t.Errorf("probe request %q", m)
		}
	}
	if _, err := s.Probe(ctx, "ghost"); code(t, err) != httpx.CodeNotFound {
		t.Fatalf("probe of an unknown alias: %v", err)
	}
}

// TestProxyRouteBodyErrors covers how the two device routes reject bodies they cannot use.
func TestProxyRouteBodyErrors(t *testing.T) {
	admin := &httpx.Actor{Kind: httpx.ActorAdmin, ID: "tok", Scopes: []string{"dev"}}
	t.Run("chat body must be json", func(t *testing.T) {
		routes := stubRoutes(t)
		_, err := runRoute(t, routes, "/providers/{alias}/chat", "stub", chatTarget("app", "", ""), admin, strings.NewReader("nope"), "application/json")
		if code(t, err) != httpx.CodeInvalidArgument {
			t.Fatalf("non-json chat body: %v", err)
		}
	})
	t.Run("chat body must name the shape", func(t *testing.T) {
		routes := stubRoutes(t)
		_, err := runRoute(t, routes, "/providers/{alias}/chat", "stub", chatTarget("app", "", ""), admin, strings.NewReader(`{"messages":[{}`), "application/json")
		if code(t, err) != httpx.CodeInvalidArgument {
			t.Fatalf("truncated chat body: %v", err)
		}
	})
	t.Run("chat rejects unknown fields", func(t *testing.T) {
		routes := stubRoutes(t)
		_, err := runRoute(t, routes, "/providers/{alias}/chat", "stub", chatTarget("app", "", ""), admin, strings.NewReader(`{"messages":[],"model":"injected"}`), "application/json")
		if code(t, err) != httpx.CodeInvalidArgument {
			t.Fatalf("unknown chat field: %v", err)
		}
	})
	t.Run("transcribe body must be multipart", func(t *testing.T) {
		routes := stubRoutes(t)
		_, err := runRoute(t, routes, "/providers/{alias}/transcribe", "stubstt", transcribeTarget("app", "ios"), admin, strings.NewReader(`{}`), "application/json")
		if code(t, err) != httpx.CodeInvalidArgument {
			t.Fatalf("non-multipart body: %v", err)
		}
	})
	t.Run("transcribe denies before parsing the body", func(t *testing.T) {
		// A device with no deployment never reaches the multipart parser, so a body that would not
		// even parse must not change the answer.
		routes := stubRoutes(t, RouteDeps{Deployments: (&fakeDeployments{ok: false}).fn()})
		_, err := runRoute(t, routes, "/providers/{alias}/transcribe", "stubstt", transcribeTarget("app", "ios"), &httpx.Actor{Kind: httpx.ActorDevice, ID: "dev-1"}, strings.NewReader("not multipart"), "multipart/form-data; boundary=x")
		if code(t, err) != httpx.CodeDenied {
			t.Fatalf("denied transcribe: %v", err)
		}
	})
	t.Run("transcribe needs a file part", func(t *testing.T) {
		routes := stubRoutes(t)
		var buf bytes.Buffer
		w := multipart.NewWriter(&buf)
		if e := w.WriteField("language", "en"); e != nil {
			t.Fatal(e)
		}
		_ = w.Close()
		_, err := runRoute(t, routes, "/providers/{alias}/transcribe", "stubstt", transcribeTarget("app", "ios"), admin, &buf, w.FormDataContentType())
		if code(t, err) != httpx.CodeInvalidArgument || !strings.Contains(err.Error(), "audio file") {
			t.Fatalf("missing file part: %v", err)
		}
	})
	t.Run("transcribe service errors propagate", func(t *testing.T) {
		routes := stubRoutes(t)
		body, ct := cov3Multipart("clip.txt", "text/plain", []byte("x"), nil)
		_, err := runRoute(t, routes, "/providers/{alias}/transcribe", "stubstt", transcribeTarget("app", "ios"), admin, body, ct)
		if code(t, err) != httpx.CodeInvalidArgument {
			t.Fatalf("unsupported upload: %v", err)
		}
		body, ct = cov3Multipart("clip.wav", "audio/wav", []byte("x"), nil)
		_, err = runRoute(t, routes, "/providers/{alias}/transcribe", "stub", transcribeTarget("app", "ios"), admin, body, ct)
		if code(t, err) != httpx.CodeInvalidArgument {
			t.Fatalf("audio to an llm alias: %v", err)
		}
	})
}

// cov3Multipart builds one audio part with an explicit content type and extra fields.
func cov3Multipart(name, media string, payload []byte, fields map[string]string) (io.Reader, string) {
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	part, e := w.CreatePart(textproto.MIMEHeader{
		"Content-Disposition": {`form-data; name="file"; filename="` + name + `"`},
		"Content-Type":        {media},
	})
	if e != nil {
		panic(e)
	}
	if _, e := part.Write(payload); e != nil {
		panic(e)
	}
	for k, v := range fields {
		_ = w.WriteField(k, v)
	}
	_ = w.Close()
	return &buf, w.FormDataContentType()
}

// TestTranscribeRouteDeclaredBytes pins that an upload may declare its own size, which is what the
// mobile hosts send, and that the declaration is validated.
func TestTranscribeRouteDeclaredBytes(t *testing.T) {
	routes := stubRoutes(t)
	admin := &httpx.Actor{Kind: httpx.ActorAdmin, ID: "tok", Scopes: []string{"dev"}}
	body, ct := cov3Multipart("clip.wav", "audio/wav", []byte("fake-audio"), map[string]string{"bytes": "10"})
	if status, err := runRoute(t, routes, "/providers/{alias}/transcribe", "stubstt", transcribeTarget("app", "ios"), admin, body, ct); err != nil || status != 200 {
		t.Fatalf("declared size: status=%d err=%v", status, err)
	}
	// A declaration above the ceiling is refused even though the part itself is tiny.
	body, ct = cov3Multipart("clip.wav", "audio/wav", []byte("fake-audio"), map[string]string{"bytes": strconv.Itoa(11 << 20)})
	if _, err := runRoute(t, routes, "/providers/{alias}/transcribe", "stubstt", transcribeTarget("app", "ios"), admin, body, ct); code(t, err) != httpx.CodeInvalidArgument {
		t.Fatalf("oversized declaration: %v", err)
	}
	// A garbage declaration falls back to the part size rather than becoming zero.
	body, ct = cov3Multipart("clip.wav", "audio/wav", []byte("fake-audio"), map[string]string{"bytes": "ten"})
	if status, err := runRoute(t, routes, "/providers/{alias}/transcribe", "stubstt", transcribeTarget("app", "ios"), admin, body, ct); err != nil || status != 200 {
		t.Fatalf("unparsable declaration: status=%d err=%v", status, err)
	}
	// The language field reaches the fake driver's transcript only via the provider, so the route
	// must at least accept it.
	body, ct = cov3Multipart("clip.wav", "audio/wav", []byte("fake-audio"), map[string]string{"language": "fr"})
	if status, err := runRoute(t, routes, "/providers/{alias}/transcribe", "stubstt", transcribeTarget("app", "ios"), admin, body, ct); err != nil || status != 200 {
		t.Fatalf("language field: status=%d err=%v", status, err)
	}
}

// TestDeviceGrantContextFromQuery pins the unwired fallback of grantContext: without a manifest
// lookup the route forwards the caller's declared capabilities, dropping blank entries.
func TestDeviceGrantContextFromQuery(t *testing.T) {
	device := &httpx.Actor{Kind: httpx.ActorDevice, ID: "dev-1"}
	dep := &fakeDeployments{ok: true}
	authz := &fakeAuth{allowed: true}
	routes := stubRoutes(t, RouteDeps{Authorizer: authz, Deployments: dep.fn()})
	target := "/providers/stub/chat?app=app&platform=watchos&capabilities=" + url.QueryEscape("ai.chat, ,store.write")
	if _, err := runRoute(t, routes, "/providers/{alias}/chat", "stub", target, device, strings.NewReader(`{"messages":[]}`), "application/json"); err != nil {
		t.Fatal(err)
	}
	if len(authz.calls) != 1 {
		t.Fatalf("authorize calls = %d", len(authz.calls))
	}
	want := []string{"ai.chat", "store.write"}
	if !equalStrings(authz.calls[0].requested, want) {
		t.Fatalf("requested = %v, want %v", authz.calls[0].requested, want)
	}
	// A transcribe call with no declared capability asks about voice.transcribe only.
	authz.calls = nil
	body, ct := cov3Multipart("clip.wav", "audio/wav", []byte("x"), nil)
	if _, err := runRoute(t, routes, "/providers/{alias}/transcribe", "stubstt", transcribeTarget("app", "watchos"), device, body, ct); err != nil {
		t.Fatal(err)
	}
	if len(authz.calls) != 1 || !equalStrings(authz.calls[0].requested, []string{"voice.transcribe"}) {
		t.Fatalf("requested = %v", authz.calls[0].requested)
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// TestDeviceCallsCarryTheProvidersProblem makes sure a provider failure is reported through the
// proxy route as the service's own problem, so an app sees UNAVAILABLE rather than a generic 500.
func TestDeviceCallsCarryTheProvidersProblem(t *testing.T) {
	reg, _ := cov2Registry(t)
	ctx := context.Background()
	if err := reg.Upsert(ctx, Provider{Alias: "stub", Kind: "llm", Driver: "openai", BaseURL: "https://x.test", Model: "m"}); err != nil {
		t.Fatal(err)
	}
	rt := &cov3DeniedTransport{}
	svc := &Service{Reg: reg, HTTP: func(Provider) *http.Client { return &http.Client{Transport: rt} }}
	authz := &fakeAuth{allowed: true}
	dep := &fakeDeployments{ok: true}
	routes := Routes(reg, svc, RouteDeps{Authorizer: authz, Deployments: dep.fn()})
	_, err := runRoute(t, routes, "/providers/{alias}/chat", "stub", chatTarget("app", "ios", "ai.chat"), &httpx.Actor{Kind: httpx.ActorDevice, ID: "dev-1"}, strings.NewReader(`{"messages":[{"role":"user","content":"hi"}]}`), "application/json")
	if code(t, err) != httpx.CodeUnavailable {
		t.Fatalf("device call over a dead provider: %v", err)
	}
	if len(authz.calls) != 1 || authz.calls[0].method != "ai.chat" || authz.calls[0].version != 1 {
		t.Fatalf("the proxy consulted the authorizer wrongly: %+v", authz.calls)
	}
}

// TestAdminRoutesReportStorageFailures: the admin surface must not answer with an empty list, a
// phantom provider or a 204 while the store itself is failing.
func TestAdminRoutesReportStorageFailures(t *testing.T) {
	ctx := context.Background()
	t.Run("list", func(t *testing.T) {
		reg, db := cov2Registry(t)
		if err := reg.Upsert(ctx, Provider{Alias: "a", Kind: "llm", Driver: "fake", Model: "m"}); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`DROP TABLE providers`); err != nil {
			t.Fatal(err)
		}
		if _, _, err := cov2Call(t, Routes(reg, &Service{Reg: reg}), "GET", "/admin/providers", cov2Admin, "/admin/providers", nil, "", nil); err == nil {
			t.Fatal("a broken store listed as an empty registry")
		}
	})
	t.Run("created row cannot be read back", func(t *testing.T) {
		reg, db := cov2Registry(t)
		// Registration writes the row and reads it back; a store that loses it in between must be an
		// error rather than a provider the caller cannot address.
		if _, err := db.Exec(`CREATE TRIGGER cov2_drop_it AFTER INSERT ON providers BEGIN DELETE FROM providers WHERE id=NEW.id; END`); err != nil {
			t.Fatal(err)
		}
		body := strings.NewReader(`{"alias":"a","kind":"llm","driver":"fake","model":"m"}`)
		if _, _, err := cov2Call(t, Routes(reg, &Service{Reg: reg}), "POST", "/admin/providers", cov2Admin, "/admin/providers", body, "application/json", nil); err == nil {
			t.Fatal("a registration that vanished was reported as successful")
		}
	})
	t.Run("delete", func(t *testing.T) {
		reg, db := cov2Registry(t)
		if _, err := db.Exec(`CREATE TRIGGER cov2_reject_delete BEFORE DELETE ON providers BEGIN SELECT RAISE(ABORT, 'cov2 delete rejected'); END`); err != nil {
			t.Fatal(err)
		}
		if err := reg.Upsert(ctx, Provider{Alias: "a", Kind: "llm", Driver: "fake", Model: "m"}); err != nil {
			t.Fatal(err)
		}
		_, _, err := cov2Call(t, Routes(reg, &Service{Reg: reg}), "DELETE", "/admin/providers/{alias}", cov2Admin, "/admin/providers/a", nil, "", map[string]string{"alias": "a"})
		if err == nil {
			t.Fatal("a rejected delete reported success")
		}
		if !strings.Contains(err.Error(), "cov2 delete rejected") {
			t.Fatalf("error hides the storage failure: %v", err)
		}
	})
	t.Run("transcribe body must be multipart", func(t *testing.T) {
		routes := stubRoutes(t)
		req := httptest.NewRequest("POST", "/providers/stubstt/transcribe?app=app&platform=ios", strings.NewReader("not multipart"))
		req.Header.Set("Content-Type", "multipart/form-data; boundary=none")
		req.SetPathValue("alias", "stubstt")
		req = req.WithContext(httpx.WithActor(req.Context(), &httpx.Actor{Kind: httpx.ActorAdmin, Scopes: []string{"dev"}}))
		for _, rt := range routes {
			if rt.Pattern == "/providers/{alias}/transcribe" {
				err := rt.Handler(httptest.NewRecorder(), req)
				if code(t, err) != httpx.CodeInvalidArgument {
					t.Fatalf("broken multipart body: %v", err)
				}
				return
			}
		}
		t.Fatal("transcribe route missing")
	})
}
