package providers

import (
	"bytes"
	"context"
	"errors"
	"io"
	"mime/multipart"
	"net/http/httptest"
	"net/textproto"
	"reflect"
	"strings"
	"testing"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/permissions"
	"github.com/dbirks/smush/internal/testutil"
)

type authCall struct {
	app, device, platform, method string
	requested                     []string
	version                       int
}

// fakeAuth records what the routes ask the capability service to decide.
type fakeAuth struct {
	calls   []authCall
	allowed bool
	reason  string
	err     error // error returned by Authorize itself (as permissions.Service does on denials)
}

func (f *fakeAuth) Authorize(_ context.Context, appID, deviceID, platform string, requested []string, method string, version int) (permissions.Decision, error) {
	f.calls = append(f.calls, authCall{appID, deviceID, platform, method, requested, version})
	if f.err != nil {
		return permissions.Decision{Method: method, Reason: f.reason}, f.err
	}
	return permissions.Decision{Method: method, Allowed: f.allowed, Reason: f.reason}, nil
}

// fakeDeployments answers the deployment probe and records its arguments.
type fakeDeployments struct {
	calls [][2]string
	ok    bool
	err   error
}

func (f *fakeDeployments) Check(_ context.Context, deviceID, appID string) (bool, error) {
	f.calls = append(f.calls, [2]string{deviceID, appID})
	return f.ok, f.err
}

func (f *fakeDeployments) fn() DeploymentCheck {
	return func(ctx context.Context, deviceID, appID string) (bool, error) { return f.Check(ctx, deviceID, appID) }
}

// stubRoutes serves a registry with fake providers only, so no route test needs the network.
func stubRoutes(t *testing.T, deps ...RouteDeps) []httpx.Route {
	t.Helper()
	reg := NewRegistry(testutil.DB(t), nil)
	ctx := context.Background()
	for _, p := range []Provider{{Alias: "stub", Kind: "llm", Driver: "fake", Model: "m"}, {Alias: "stubstt", Kind: "stt", Driver: "fake", Model: "m"}} {
		if e := reg.Upsert(ctx, p); e != nil {
			t.Fatal(e)
		}
	}
	return Routes(reg, &Service{Reg: reg}, deps...)
}

func runRoute(t *testing.T, routes []httpx.Route, pattern, alias, target string, actor *httpx.Actor, body io.Reader, contentType string) (int, error) {
	t.Helper()
	for _, rt := range routes {
		if rt.Pattern != pattern {
			continue
		}
		if rt.Handler == nil {
			t.Fatal("route has no handler")
		}
		req := httptest.NewRequest(rt.Method, target, body)
		req.Header.Set("Idempotency-Key", "test-key")
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		req.SetPathValue("alias", alias)
		if actor != nil {
			req = req.WithContext(httpx.WithActor(req.Context(), actor))
		}
		w := httptest.NewRecorder()
		err := rt.Handler(w, req)
		return w.Code, err
	}
	t.Fatalf("route %s not found", pattern)
	return 0, nil
}

func chatTarget(app, platform, capabilities string) string {
	target := "/providers/stub/chat"
	if app != "" {
		target += "?app=" + app
	}
	if platform != "" {
		target += "&platform=" + platform
	}
	if capabilities != "" {
		target += "&capabilities=" + capabilities
	}
	return target
}

func multipartAudio(t *testing.T) (io.Reader, string) {
	t.Helper()
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	// The service checks the declared media type against the file extension, so the part has to
	// look like a real wav upload rather than CreateFormFile's octet-stream default.
	part, e := w.CreatePart(textproto.MIMEHeader{
		"Content-Disposition": {`form-data; name="file"; filename="clip.wav"`},
		"Content-Type":        {"audio/wav"},
	})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = part.Write([]byte("fake-audio")); e != nil {
		t.Fatal(e)
	}
	if e := w.Close(); e != nil {
		t.Fatal(e)
	}
	return &buf, w.FormDataContentType()
}

func transcribeTarget(app, platform string) string {
	target := "/providers/stubstt/transcribe?app=" + app
	if platform != "" {
		target += "&platform=" + platform
	}
	return target
}

// TestDeviceCallsRequireDeploymentAndGrant is the M1-R-002 core: an authenticated device gets
// nothing without a deployment of the app and an allow decision for the invoked capability.
func TestDeviceCallsRequireDeploymentAndGrant(t *testing.T) {
	device := &httpx.Actor{Kind: httpx.ActorDevice, ID: "dev-1"}

	// No wiring at all: denied before anything is consulted.
	_, err := runRoute(t, stubRoutes(t), "/providers/{alias}/chat", "stub", chatTarget("app", "watchos", ""), device, strings.NewReader(`{"messages":[]}`), "application/json")
	if code(t, err) != httpx.CodeDenied {
		t.Fatalf("no deployment check: want DENIED, got %v", err)
	}

	// Deployment check wired, no authorizer: still denied, and the deployment was consulted first.
	dep := &fakeDeployments{ok: true}
	_, err = runRoute(t, stubRoutes(t, RouteDeps{Deployments: dep.fn()}), "/providers/{alias}/chat", "stub", chatTarget("app", "watchos", ""), device, strings.NewReader(`{"messages":[]}`), "application/json")
	if code(t, err) != httpx.CodeDenied {
		t.Fatalf("no authorizer: want DENIED, got %v", err)
	}
	if len(dep.calls) != 1 || dep.calls[0] != [2]string{"dev-1", "app"} {
		t.Fatalf("deployment probes: %v", dep.calls)
	}

	// Deployment missing: denied and the capability service is not even asked.
	dep = &fakeDeployments{ok: false}
	authz := &fakeAuth{allowed: true}
	_, err = runRoute(t, stubRoutes(t, RouteDeps{Authorizer: authz, Deployments: dep.fn()}), "/providers/{alias}/chat", "stub", chatTarget("app", "watchos", ""), device, strings.NewReader(`{"messages":[]}`), "application/json")
	if code(t, err) != httpx.CodeDenied || len(authz.calls) != 0 {
		t.Fatalf("missing deployment: err %v authorizer calls %d", err, len(authz.calls))
	}

	// Deployment error propagates instead of being swallowed into an allow.
	dep = &fakeDeployments{err: errors.New("store went away")}
	_, err = runRoute(t, stubRoutes(t, RouteDeps{Deployments: dep.fn()}), "/providers/{alias}/chat", "stub", chatTarget("app", "watchos", ""), device, strings.NewReader(`{"messages":[]}`), "application/json")
	if err == nil || !strings.Contains(err.Error(), "store went away") {
		t.Fatalf("deployment error: %v", err)
	}

	// Capability denied: DENIED, with the reason, and no provider call.
	dep = &fakeDeployments{ok: true}
	authz = &fakeAuth{allowed: false, reason: "no-grant"}
	_, err = runRoute(t, stubRoutes(t, RouteDeps{Authorizer: authz, Deployments: dep.fn()}), "/providers/{alias}/chat", "stub", chatTarget("app", "watchos", ""), device, strings.NewReader(`{"messages":[]}`), "application/json")
	if code(t, err) != httpx.CodeDenied || !strings.Contains(err.Error(), "no-grant") {
		t.Fatalf("denied grant: %v", err)
	}

	// Allowed: the request goes through, with method ai.chat version 1.
	authz = &fakeAuth{allowed: true, reason: "granted"}
	status, err := runRoute(t, stubRoutes(t, RouteDeps{Authorizer: authz, Deployments: dep.fn()}), "/providers/{alias}/chat", "stub", chatTarget("app", "watchos", ""), device, strings.NewReader(`{"messages":[{"role":"user","content":"hi"}]}`), "application/json")
	if err != nil || status != 200 {
		t.Fatalf("allowed device call: status %d err %v", status, err)
	}
	want := authCall{app: "app", device: "dev-1", platform: "watchos", method: "ai.chat", requested: []string{"ai.chat"}, version: 1}
	if len(authz.calls) != 1 || !reflect.DeepEqual(authz.calls[0], want) {
		t.Fatalf("authorize calls: %+v, want %+v", authz.calls, want)
	}

	// Transcribe asks about voice.transcribe, not ai.chat.
	authz = &fakeAuth{allowed: true}
	body, ct := multipartAudio(t)
	status, err = runRoute(t, stubRoutes(t, RouteDeps{Authorizer: authz, Deployments: dep.fn()}), "/providers/{alias}/transcribe", "stubstt", transcribeTarget("app", "ios"), device, body, ct)
	if err != nil || status != 200 {
		t.Fatalf("allowed transcribe: status %d err %v", status, err)
	}
	if len(authz.calls) != 1 || authz.calls[0].method != "voice.transcribe" || authz.calls[0].version != 1 || authz.calls[0].platform != "ios" {
		t.Fatalf("transcribe authorize call: %+v", authz.calls)
	}
	if strings.Join(authz.calls[0].requested, ",") != "voice.transcribe" {
		t.Fatalf("transcribe requested: %v", authz.calls[0].requested)
	}
}

// TestDeviceDenialWithoutPlatformOrAnonymous pins the fail-closed edges of the device path.
func TestDeviceDenialWithoutPlatformOrAnonymous(t *testing.T) {
	device := &httpx.Actor{Kind: httpx.ActorDevice, ID: "dev-1"}
	dep := &fakeDeployments{ok: true}
	authz := &fakeAuth{allowed: true}
	deps := RouteDeps{Authorizer: authz, Deployments: dep.fn()}

	// No platform claim and no wired lookup: the route cannot pick a target, so it denies.
	_, err := runRoute(t, stubRoutes(t, deps), "/providers/{alias}/chat", "stub", chatTarget("app", "", ""), device, strings.NewReader(`{"messages":[]}`), "application/json")
	if code(t, err) != httpx.CodeDenied || len(authz.calls) != 0 {
		t.Fatalf("missing platform: err %v authorize calls %d", err, len(authz.calls))
	}

	// Missing app parameter is a client error, before any authorization decision.
	_, err = runRoute(t, stubRoutes(t, deps), "/providers/{alias}/chat", "stub", "/providers/stub/chat", device, strings.NewReader(`{"messages":[]}`), "application/json")
	if code(t, err) != httpx.CodeInvalidArgument {
		t.Fatalf("missing app: %v", err)
	}

	// Anonymous callers (AuthAny rejects them upstream, but the handler must not allow them).
	_, err = runRoute(t, stubRoutes(t, deps), "/providers/{alias}/chat", "stub", chatTarget("app", "watchos", ""), nil, strings.NewReader(`{"messages":[]}`), "application/json")
	if code(t, err) != httpx.CodeUnauthenticated {
		t.Fatalf("anonymous: %v", err)
	}

	// A wired manifest lookup is authoritative: the device may not choose its own platform.
	lookupCalls := 0
	authz = &fakeAuth{allowed: true}
	depsRequested := RouteDeps{
		Authorizer:  authz,
		Deployments: dep.fn(),
		Requested: func(_ context.Context, appID string) ([]string, string, error) {
			lookupCalls++
			return []string{"ai.chat", "store.write"}, "watchos", nil
		},
	}
	status, err := runRoute(t, stubRoutes(t, depsRequested), "/providers/{alias}/chat", "stub", chatTarget("app", "ios", "voice.transcribe"), device, strings.NewReader(`{"messages":[]}`), "application/json")
	if err != nil || status != 200 {
		t.Fatalf("lookup wired call: status %d err %v", status, err)
	}
	if lookupCalls != 1 || len(authz.calls) != 1 {
		t.Fatalf("lookup calls %d, authorize calls %d", lookupCalls, len(authz.calls))
	}
	if authz.calls[0].platform != "watchos" || strings.Join(authz.calls[0].requested, ",") != "ai.chat,store.write" {
		t.Fatalf("query params overrode the lookup: %+v", authz.calls[0])
	}

	// A failing lookup denies rather than falling back to the caller's claims.
	authz = &fakeAuth{allowed: true}
	failing := RouteDeps{Authorizer: authz, Deployments: dep.fn(), Requested: func(context.Context, string) ([]string, string, error) {
		return nil, "", errors.New("manifest unavailable")
	}}
	_, err = runRoute(t, stubRoutes(t, failing), "/providers/{alias}/chat", "stub", chatTarget("app", "watchos", ""), device, strings.NewReader(`{"messages":[]}`), "application/json")
	if err == nil || !strings.Contains(err.Error(), "manifest unavailable") || len(authz.calls) != 0 {
		t.Fatalf("failing lookup: err %v authorize calls %d", err, len(authz.calls))
	}

	// The authorizer's own error (permissions.Service returns a DENIED problem) is passed through.
	authz = &fakeAuth{err: httpx.Errorf(httpx.CodeDenied, "capability denied")}
	_, err = runRoute(t, stubRoutes(t, RouteDeps{Authorizer: authz, Deployments: dep.fn()}), "/providers/{alias}/chat", "stub", chatTarget("app", "watchos", ""), device, strings.NewReader(`{"messages":[]}`), "application/json")
	if code(t, err) != httpx.CodeDenied {
		t.Fatalf("authorizer error: %v", err)
	}
}

// TestAdminActorNeedsDevScope: the console/CLI path stays usable, but only with the dev scope and
// only for the apps a scoped token may touch.
func TestAdminActorNeedsDevScope(t *testing.T) {
	dep := &fakeDeployments{ok: false}
	deps := RouteDeps{Deployments: dep.fn()}
	routes := stubRoutes(t, deps)

	if _, err := runRoute(t, routes, "/providers/{alias}/chat", "stub", chatTarget("app", "", ""), &httpx.Actor{Kind: httpx.ActorAdmin}, strings.NewReader(`{"messages":[]}`), "application/json"); code(t, err) != httpx.CodeForbidden {
		t.Fatalf("admin without scope: %v", err)
	}
	if _, err := runRoute(t, routes, "/providers/{alias}/chat", "stub", chatTarget("app", "", ""), &httpx.Actor{Kind: httpx.ActorAdmin, Scopes: []string{"devices"}}, strings.NewReader(`{"messages":[]}`), "application/json"); code(t, err) != httpx.CodeForbidden {
		t.Fatalf("admin with another scope only: %v", err)
	}
	// The "admin" superscope implies dev, as everywhere else in the API.
	if status, err := runRoute(t, routes, "/providers/{alias}/chat", "stub", chatTarget("app", "", ""), &httpx.Actor{Kind: httpx.ActorAdmin, Scopes: []string{"admin"}}, strings.NewReader(`{"messages":[]}`), "application/json"); err != nil || status != 200 {
		t.Fatalf("admin with superscope: status %d err %v", status, err)
	}
	status, err := runRoute(t, routes, "/providers/{alias}/chat", "stub", chatTarget("app", "", ""), &httpx.Actor{Kind: httpx.ActorAdmin, Scopes: []string{"dev"}, ID: "tok"}, strings.NewReader(`{"messages":[{"role":"user","content":"hi"}]}`), "application/json")
	if err != nil || status != 200 {
		t.Fatalf("admin with dev scope: status %d err %v", status, err)
	}
	if len(dep.calls) != 0 {
		t.Fatalf("deployment probe applied to an admin actor: %v", dep.calls)
	}
	// A token restricted to another app cannot borrow this one.
	if _, err := runRoute(t, routes, "/providers/{alias}/chat", "stub", chatTarget("app", "", ""), &httpx.Actor{Kind: httpx.ActorAdmin, Scopes: []string{"dev"}, AppIDs: []string{"other"}}, strings.NewReader(`{"messages":[]}`), "application/json"); code(t, err) != httpx.CodeForbidden {
		t.Fatalf("token scoped to another app: %v", err)
	}
}
