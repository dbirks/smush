package httpx_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/dbirks/smush/internal/httpx"
)

// This file covers the request-side vocabulary: Actor authorisation helpers, context lookup and
// the body/limit request helpers. It asserts behaviour as implemented, including deliberate
// leniencies (no Content-Type sniffing, prefix-numeric ?limit=) so a later change is a conscious one.

type sampleBody struct {
	Name string `json:"name"`
	TTL  int    `json:"ttl"`
}

// newBodyRequest builds a POST request with an explicit body and content type ("" = header omitted).
func newBodyRequest(t *testing.T, contentType, payload string) *http.Request {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "/api/v1/apps/notes/tokens", strings.NewReader(payload))
	if contentType == "" {
		r.Header.Del("Content-Type")
	} else {
		r.Header.Set("Content-Type", contentType)
	}
	t.Cleanup(func() { _ = r.Body.Close() })
	return r
}

// asProblem asserts err is a *httpx.Problem and returns it.
func asProblem(t *testing.T, err error) *httpx.Problem {
	t.Helper()
	if err == nil {
		t.Fatal("want a problem, got nil")
	}
	var p *httpx.Problem
	if !errors.As(err, &p) || p == nil {
		t.Fatalf("want *httpx.Problem, got %T: %v", err, err)
	}
	return p
}

func checkProblem(t *testing.T, err error, wantCode, wantMsgPart string) {
	t.Helper()
	p := asProblem(t, err)
	if p.Code != wantCode {
		t.Errorf("code = %q, want %q (%v)", p.Code, wantCode, p)
	}
	if !strings.Contains(p.Message, wantMsgPart) {
		t.Errorf("message = %q, want it to contain %q", p.Message, wantMsgPart)
	}
}

// limitRequest builds a GET request with a raw (already percent-encoded) query string.
func limitRequest(t *testing.T, rawQuery string) *http.Request {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, "/api/v1/apps?"+rawQuery, nil)
	return r
}

// --------------------------------------------------------------------------- Actor.HasScope

func TestActorHasScope(t *testing.T) {
	var nilActor *httpx.Actor
	cases := []struct {
		name   string
		actor  *httpx.Actor
		scope  string
		want   bool
		reason string
	}{
		{"nil actor", nilActor, "admin", false, "nil actor is never authorised"},
		{"nil actor empty scope", nilActor, "", false, "nil actor is never authorised"},
		{"anonymous without scopes", &httpx.Actor{Kind: httpx.ActorAnonymous}, "apps:read", false, "anonymous"},
		{"anonymous holding admin", &httpx.Actor{Kind: httpx.ActorAnonymous, Scopes: []string{"admin"}}, "admin", false, "scope list only counts for admins"},
		{"device holding admin", &httpx.Actor{Kind: httpx.ActorDevice, ID: "dev_1", Scopes: []string{"admin"}}, "admin", false, "devices carry no admin scopes"},
		{"device asking empty scope", &httpx.Actor{Kind: httpx.ActorDevice, Scopes: []string{"admin"}}, "", false, "devices carry no admin scopes"},
		{"admin without scopes", &httpx.Actor{Kind: httpx.ActorAdmin, ID: "adm_1"}, "apps:read", false, "no scopes granted"},
		{"admin empty scope list", &httpx.Actor{Kind: httpx.ActorAdmin, Scopes: []string{}}, "apps:read", false, "no scopes granted"},
		{"admin exact scope", &httpx.Actor{Kind: httpx.ActorAdmin, Scopes: []string{"apps:read"}}, "apps:read", true, "granted"},
		{"admin other scope", &httpx.Actor{Kind: httpx.ActorAdmin, Scopes: []string{"apps:read"}}, "apps:write", false, "not granted"},
		{"admin superscope grants narrow scope", &httpx.Actor{Kind: httpx.ActorAdmin, Scopes: []string{"admin"}}, "releases:publish", true, `"admin" matches every scope`},
		{"admin superscope asks for admin", &httpx.Actor{Kind: httpx.ActorAdmin, Scopes: []string{"admin"}}, "admin", true, `"admin" matches itself`},
		{"admin superscope among others", &httpx.Actor{Kind: httpx.ActorAdmin, Scopes: []string{"apps:read", "admin", "deploy"}}, "releases:publish", true, `"admin" anywhere in the list`},
		{"admin later scope in list", &httpx.Actor{Kind: httpx.ActorAdmin, Scopes: []string{"apps:read", "deploy"}}, "deploy", true, "scan covers the whole list"},
		{"admin asks empty scope without superscope", &httpx.Actor{Kind: httpx.ActorAdmin, Scopes: []string{"deploy"}}, "", false, "empty scope is not a wildcard"},
		{"admin asks empty scope with superscope", &httpx.Actor{Kind: httpx.ActorAdmin, Scopes: []string{"admin"}}, "", true, `"admin" also matches an empty requested scope`},
		{"admin asks Admin case-sensitively", &httpx.Actor{Kind: httpx.ActorAdmin, Scopes: []string{"Admin"}}, "admin", false, "scope names are compared exactly"},
		{"session admin", &httpx.Actor{Kind: httpx.ActorAdmin, ID: "adm_1", Session: true, Scopes: []string{"apps:read"}}, "apps:read", true, "session flag does not change scoping"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.actor.HasScope(tc.scope); got != tc.want {
				t.Errorf("HasScope(%q) = %v, want %v (%s)", tc.scope, got, tc.want, tc.reason)
			}
		})
	}
}

func TestActorHasScopeDoesNotMutateScopes(t *testing.T) {
	scopes := []string{"apps:read", "deploy"}
	a := &httpx.Actor{Kind: httpx.ActorAdmin, Scopes: scopes}
	a.HasScope("deploy")
	a.HasScope("admin")
	if strings.Join(scopes, ",") != "apps:read,deploy" {
		t.Errorf("HasScope mutated the caller's slice: %v", scopes)
	}
}

// --------------------------------------------------------------------------- Actor.AllowsApp

func TestActorAllowsApp(t *testing.T) {
	var nilActor *httpx.Actor
	cases := []struct {
		name  string
		actor *httpx.Actor
		appID string
		want  bool
	}{
		{"nil actor", nilActor, "notes", false},
		{"nil actor empty app", nilActor, "", false},
		{"global admin token", &httpx.Actor{Kind: httpx.ActorAdmin, ID: "adm_1"}, "notes", true},
		{"admin nil AppIDs", &httpx.Actor{Kind: httpx.ActorAdmin, AppIDs: nil}, "anything", true},
		{"admin empty AppIDs", &httpx.Actor{Kind: httpx.ActorAdmin, AppIDs: []string{}}, "anything", true},
		{"app scoped hit", &httpx.Actor{Kind: httpx.ActorAdmin, AppIDs: []string{"notes"}}, "notes", true},
		{"app scoped miss", &httpx.Actor{Kind: httpx.ActorAdmin, AppIDs: []string{"notes"}}, "chat", false},
		{"app scoped miss on empty app", &httpx.Actor{Kind: httpx.ActorAdmin, AppIDs: []string{"notes"}}, "", false},
		{"app scoped two apps", &httpx.Actor{Kind: httpx.ActorAdmin, AppIDs: []string{"notes", "chat"}}, "chat", true},
		{"app scoped last element", &httpx.Actor{Kind: httpx.ActorAdmin, AppIDs: []string{"a", "b", "chat"}}, "chat", true},
		{"app scoped case sensitive", &httpx.Actor{Kind: httpx.ActorAdmin, AppIDs: []string{"notes"}}, "Notes", false},
		{"app scoped superscope still restricted", &httpx.Actor{Kind: httpx.ActorAdmin, Scopes: []string{"admin"}, AppIDs: []string{"notes"}}, "chat", false},
		{"device scoped hit", &httpx.Actor{Kind: httpx.ActorDevice, ID: "dev_1", AppIDs: []string{"notes"}}, "notes", true},
		{"device scoped miss", &httpx.Actor{Kind: httpx.ActorDevice, ID: "dev_1", AppIDs: []string{"notes"}}, "chat", false},
		{"device unscoped is global", &httpx.Actor{Kind: httpx.ActorDevice, ID: "dev_1"}, "chat", true},
		{"anonymous unscoped is global", &httpx.Actor{Kind: httpx.ActorAnonymous}, "chat", true},
		{"blank entry matches blank app", &httpx.Actor{Kind: httpx.ActorAdmin, AppIDs: []string{""}}, "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.actor.AllowsApp(tc.appID); got != tc.want {
				t.Errorf("AllowsApp(%q) = %v, want %v", tc.appID, got, tc.want)
			}
		})
	}
}

func TestActorAllowsAppChecksNilBeforeAppIDs(t *testing.T) {
	// A nil receiver has no readable AppIDs, so the empty-list rule would return true if it were
	// checked first; the nil guard must win. (Field access on the nil pointer would panic.)
	var a *httpx.Actor
	if a.AllowsApp("notes") {
		t.Error("nil actor must not be allowed to touch an app")
	}
	if a.HasScope("admin") {
		t.Error("nil actor must not hold the admin scope")
	}
}

// --------------------------------------------------------------------------- ActorFrom

func TestActorFromEmptyContext(t *testing.T) {
	for name, ctx := range map[string]context.Context{
		"background": context.Background(),
		"todo":       context.TODO(),
		"canceled":   func() context.Context { c, cancel := context.WithCancel(context.Background()); cancel(); return c }(),
	} {
		t.Run(name, func(t *testing.T) {
			a := httpx.ActorFrom(ctx)
			if a == nil {
				t.Fatal("ActorFrom must never return nil")
			}
			if a.Kind != httpx.ActorAnonymous {
				t.Errorf("kind = %q, want %q", a.Kind, httpx.ActorAnonymous)
			}
			if a.ID != "" || a.ClientIP != "" || a.Session {
				t.Errorf("fallback actor should carry no identity: %+v", a)
			}
			if len(a.Scopes) != 0 || len(a.AppIDs) != 0 {
				t.Errorf("fallback actor should have no grants: scopes=%v appIDs=%v", a.Scopes, a.AppIDs)
			}
			if a.HasScope("admin") {
				t.Error("fallback actor must not hold any scope")
			}
			if !a.AllowsApp("notes") {
				t.Error("fallback actor has no app restriction, so AllowsApp is true; authorisation must go through HasScope/Auth")
			}
		})
	}
}

func TestActorFromRequestWithoutActor(t *testing.T) {
	// A request built by net/http (no middleware) still yields a usable anonymous actor.
	r := httptest.NewRequest(http.MethodGet, "/api/v1/apps", nil)
	a := httpx.ActorFrom(r.Context())
	if a == nil || a.Kind != httpx.ActorAnonymous {
		t.Fatalf("actor = %+v, want anonymous non-nil", a)
	}
}

func TestActorFromWrongTypeAndNilPointer(t *testing.T) {
	cases := []struct {
		name string
		ctx  context.Context
	}{
		{"nil actor stored", httpx.WithActor(context.Background(), nil)},
		{"wrapped nil actor", httpx.WithActor(context.Background(), (*httpx.Actor)(nil))},
		{"with request id only", httpx.WithRequestID(context.Background(), "req-1")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := httpx.ActorFrom(tc.ctx); got == nil || got.Kind != httpx.ActorAnonymous {
				t.Errorf("ActorFrom = %+v, want anonymous non-nil", got)
			}
		})
	}
}

func TestWithActorRoundTrip(t *testing.T) {
	want := &httpx.Actor{Kind: httpx.ActorAdmin, ID: "adm_1", Scopes: []string{"apps:read"}, AppIDs: []string{"notes"}, ClientIP: "203.0.113.9"}
	ctx := httpx.WithActor(context.Background(), want)
	got := httpx.ActorFrom(ctx)
	if got != want {
		t.Errorf("ActorFrom returned %+v, want the stored pointer %p", got, want)
	}
	// Nested context keeps the actor and independent values coexisting.
	nested := httpx.WithRequestID(ctx, "req-77")
	if httpx.ActorFrom(nested) != want {
		t.Error("actor lost through a derived context")
	}
	if httpx.RequestID(nested) != "req-77" {
		t.Error("request id lost")
	}
	if httpx.RequestID(ctx) != "" {
		t.Error("parent request id should stay empty")
	}
	// Attaching to an http.Request context path works the same way.
	r := httptest.NewRequest(http.MethodPost, "/api/v1/apps", nil).WithContext(ctx)
	if httpx.ActorFrom(r.Context()) != want {
		t.Error("actor not visible through r.Context()")
	}
	// The last writer wins; middleware re-attaching an enriched actor must be observable.
	overridden := &httpx.Actor{Kind: httpx.ActorDevice, ID: "dev_1"}
	if got := httpx.ActorFrom(httpx.WithActor(ctx, overridden)); got != overridden {
		t.Errorf("WithActor did not override: %+v", got)
	}
	// A fresh empty context keeps handing out a throwaway actor rather than the stored one.
	if httpx.ActorFrom(context.Background()) == want {
		t.Error("anonymous fallback must not be a shared singleton with the stored actor")
	}
}

func TestActorFromFallbackIsNotSharedWithCaller(t *testing.T) {
	// Callers may enrich the returned struct; it must not poison later lookups.
	a := httpx.ActorFrom(context.Background())
	a.Kind = httpx.ActorAdmin
	a.Scopes = []string{"admin"}
	b := httpx.ActorFrom(context.Background())
	if b.Kind != httpx.ActorAnonymous || len(b.Scopes) != 0 {
		t.Errorf("mutating a fallback actor leaked into a later lookup: %+v", b)
	}
}

// --------------------------------------------------------------------------- DecodeJSON

func TestDecodeJSONValidBody(t *testing.T) {
	for _, ct := range []string{"application/json", "application/json; charset=utf-8", "text/plain", "application/vnd.api+json", ""} {
		t.Run("content-type "+fmt.Sprintf("%q", ct), func(t *testing.T) {
			// Content-Type is not inspected at all: a JSON body is accepted under any type header,
			// which is the implemented behaviour and what the CLI relies on.
			r := newBodyRequest(t, ct, `{"name":"notes","ttl":30}`)
			if ct == "" && r.Header.Get("Content-Type") != "" {
				t.Fatalf("test setup: expected no Content-Type header, got %q", r.Header.Get("Content-Type"))
			}
			var v sampleBody
			if err := httpx.DecodeJSON(r, &v); err != nil {
				t.Fatalf("DecodeJSON = %v, want nil", err)
			}
			if v.Name != "notes" || v.TTL != 30 {
				t.Errorf("decoded = %+v", v)
			}
		})
	}
}

func TestDecodeJSONAcceptShape(t *testing.T) {
	t.Run("field names match case-insensitively", func(t *testing.T) {
		// encoding/json default: "Name" fills the `name` field, so it is not an unknown field.
		r := newBodyRequest(t, "application/json", `{"Name":"notes","TTL":3}`)
		var v sampleBody
		if err := httpx.DecodeJSON(r, &v); err != nil {
			t.Fatalf("DecodeJSON = %v, want nil (case-insensitive match is allowed)", err)
		}
		if v.Name != "notes" {
			t.Errorf("decoded = %+v", v)
		}
	})
	t.Run("missing fields keep zero values", func(t *testing.T) {
		r := newBodyRequest(t, "application/json", `{"name":"notes"}`)
		v := sampleBody{Name: "stale", TTL: 7}
		if err := httpx.DecodeJSON(r, &v); err != nil {
			t.Fatalf("DecodeJSON = %v", err)
		}
		if v.Name != "notes" || v.TTL != 7 {
			t.Errorf("decoded = %+v, want ttl left at 7", v)
		}
	})
	t.Run("surrounding whitespace", func(t *testing.T) {
		r := newBodyRequest(t, "application/json", "\n\t {\"name\":\"notes\"} \n\n")
		var v sampleBody
		if err := httpx.DecodeJSON(r, &v); err != nil {
			t.Fatalf("trailing/leading whitespace rejected: %v", err)
		}
	})
	t.Run("json null is a no-op", func(t *testing.T) {
		r := newBodyRequest(t, "application/json", "null")
		v := sampleBody{Name: "keep"}
		if err := httpx.DecodeJSON(r, &v); err != nil {
			t.Fatalf("DecodeJSON(null) = %v, want nil", err)
		}
		if v.Name != "keep" {
			t.Errorf("null overwrote the target: %+v", v)
		}
	})
	t.Run("map target", func(t *testing.T) {
		r := newBodyRequest(t, "application/json", `{"any":"thing","nested":{"a":[1,2]}}`)
		var v map[string]any
		if err := httpx.DecodeJSON(r, &v); err != nil {
			t.Fatalf("DecodeJSON = %v", err)
		}
		if v["any"] != "thing" {
			t.Errorf("decoded = %v", v)
		}
	})
	t.Run("trailing bytes after the value", func(t *testing.T) {
		r := newBodyRequest(t, "application/json", `{"name":"notes"}`+"tail-garbage-not-read-as-json")
		// Extra bytes after the value are trailing data, so this must fail rather than half-succeed.
		checkProblem(t, httpx.DecodeJSON(r, &sampleBody{}), httpx.CodeInvalidArgument, "trailing data")
	})
}

func TestDecodeJSONRejects(t *testing.T) {
	cases := []struct {
		name        string
		payload     string
		contentType string
		wantCode    string
		wantMsgPart string
	}{
		{"unknown field", `{"name":"notes","ttlSeconds":30}`, "application/json", httpx.CodeInvalidArgument, `unknown field "ttlSeconds"`},
		{"unknown field with known one", `{"nope":1}`, "", httpx.CodeInvalidArgument, "unknown field"},
		{"trailing second object", `{"name":"a"}{"name":"b"}`, "application/json", httpx.CodeInvalidArgument, "trailing data"},
		{"trailing garbage", `{"name":"a"} oops`, "application/json", httpx.CodeInvalidArgument, "trailing data"},
		{"trailing comma", `{"name":"a"},`, "application/json", httpx.CodeInvalidArgument, "trailing data"},
		{"empty body", ``, "application/json", httpx.CodeInvalidArgument, "invalid JSON body"},
		{"whitespace only body", "   ", "application/json", httpx.CodeInvalidArgument, "invalid JSON body"},
		{"malformed json", `{"name":`, "application/json", httpx.CodeInvalidArgument, "invalid JSON body"},
		{"html body", `<html><body>nope`, "text/html", httpx.CodeInvalidArgument, "invalid JSON body"},
		{"array into struct", `[1,2]`, "application/json", httpx.CodeInvalidArgument, "invalid JSON body"},
		{"string into struct", `"notes"`, "application/json", httpx.CodeInvalidArgument, "invalid JSON body"},
		{"number into struct", `42`, "application/json", httpx.CodeInvalidArgument, "invalid JSON body"},
		{"wrong type", `{"name":42}`, "application/json", httpx.CodeInvalidArgument, "invalid JSON body"},
		{"float into int", `{"ttl":1.5}`, "application/json", httpx.CodeInvalidArgument, "invalid JSON body"},
		{"no content type and no json", `{,}`, "", httpx.CodeInvalidArgument, "invalid JSON body"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newBodyRequest(t, tc.contentType, tc.payload)
			p := asProblem(t, httpx.DecodeJSON(r, &sampleBody{}))
			if p.Code != tc.wantCode || !strings.Contains(p.Message, tc.wantMsgPart) {
				t.Errorf("problem = %+v, want %q mentioning %q", p, tc.wantCode, tc.wantMsgPart)
			}
			if p.Retryable {
				t.Errorf("INVALID_ARGUMENT must not be retryable: %+v", p)
			}
			if h := httpx.Status(p.Code); h != http.StatusBadRequest {
				t.Errorf("Status(%s) = %d, want 400", p.Code, h)
			}
		})
	}
}

func TestDecodeJSONTargetWriteShape(t *testing.T) {
	t.Run("truncated object leaves the target untouched", func(t *testing.T) {
		r := newBodyRequest(t, "application/json", `{"name":`)
		v := sampleBody{Name: "keep", TTL: 3}
		checkProblem(t, httpx.DecodeJSON(r, &v), httpx.CodeInvalidArgument, "invalid JSON body")
		if v != (sampleBody{Name: "keep", TTL: 3}) {
			t.Errorf("truncated object wrote into the target: %+v, want it left untouched", v)
		}
	})
	t.Run("trailing data keeps the first value in the target", func(t *testing.T) {
		// As implemented: DecodeJSON reports the trailing data but the first value has already been
		// decoded, so handlers must treat any error as "do not use v".
		r := newBodyRequest(t, "application/json", `{"name":"a"}{"name":"b"}`)
		v := sampleBody{}
		checkProblem(t, httpx.DecodeJSON(r, &v), httpx.CodeInvalidArgument, "trailing data")
		if v.Name != "a" {
			t.Errorf("target = %+v, want the first value decoded before the trailing-data error", v)
		}
	})
}

func TestDecodeJSONMaxBytesMidValueIsQuota(t *testing.T) {
	// The limit is hit while reading the JSON value itself: Decode reports
	// *http.MaxBytesError and the helper maps it to QUOTA so callers can back off.
	payload := `{"name":"` + strings.Repeat("x", 4096) + `"}`
	r := newBodyRequest(t, "application/json", payload)
	r.Body = http.MaxBytesReader(httptest.NewRecorder(), r.Body, 64)
	t.Cleanup(func() { _ = r.Body.Close() })

	p := asProblem(t, httpx.DecodeJSON(r, &sampleBody{}))
	if p.Code != httpx.CodeQuota {
		t.Fatalf("code = %q, want QUOTA (%v)", p.Code, p)
	}
	if !strings.Contains(p.Message, "too large") {
		t.Errorf("message = %q", p.Message)
	}
	if p.Retryable {
		t.Error("QUOTA is not flagged retryable by Errorf")
	}
	if h := httpx.Status(p.Code); h != http.StatusTooManyRequests {
		t.Errorf("Status(QUOTA) = %d, want 429", h)
	}
}

func TestDecodeJSONMaxBytesAfterValueIsInvalidArgument(t *testing.T) {
	// As implemented: when the JSON value fits inside the limit but the body keeps going past it,
	// the overflow surfaces from the drain step (io.Copy) as INVALID_ARGUMENT, not QUOTA. The two
	// codes for one condition are reported in NOTES; the assertion pins today's behaviour. The stray
	// "]" keeps dec.More() quiet so the drain step is what trips the limit.
	r := newBodyRequest(t, "application/json", `{"name":"ok"}]`+strings.Repeat("x", 4096))
	r.Body = http.MaxBytesReader(httptest.NewRecorder(), r.Body, 64)
	t.Cleanup(func() { _ = r.Body.Close() })

	checkProblem(t, httpx.DecodeJSON(r, &sampleBody{}), httpx.CodeInvalidArgument, "invalid body")
}

func TestDecodeJSONMaxBytesWrappedError(t *testing.T) {
	// The check is errors.As, so a MaxBytesReader nested in another reader still yields QUOTA.
	r := newBodyRequest(t, "application/json", "ignored")
	r.Body = wrappedMaxBytesCloser{}

	p := asProblem(t, httpx.DecodeJSON(r, &sampleBody{}))
	if p.Code != httpx.CodeQuota {
		t.Fatalf("code = %q, want QUOTA (%v)", p.Code, p)
	}
}

// wrappedMaxBytesCloser fails every read with a wrapped *http.MaxBytesError.
type wrappedMaxBytesCloser struct{}

func (wrappedMaxBytesCloser) Read([]byte) (int, error) {
	return 0, fmt.Errorf("reading upload: %w", &http.MaxBytesError{})
}
func (wrappedMaxBytesCloser) Close() error { return nil }

func TestDecodeJSONUnderLimitOK(t *testing.T) {
	payload := `{"name":"` + strings.Repeat("x", 100) + `"}`
	r := newBodyRequest(t, "application/json", payload)
	r.Body = http.MaxBytesReader(httptest.NewRecorder(), r.Body, int64(len(payload)))
	t.Cleanup(func() { _ = r.Body.Close() })
	var v sampleBody
	if err := httpx.DecodeJSON(r, &v); err != nil {
		t.Fatalf("body exactly at the limit should decode: %v", err)
	}
	if len(v.Name) != 100 {
		t.Errorf("name len = %d, want 100", len(v.Name))
	}
}

func TestDecodeJSONNilTargetIsAProblem(t *testing.T) {
	// A programming error must come back as a problem instead of panicking.
	defer func() {
		if rec := recover(); rec != nil {
			t.Fatalf("DecodeJSON(r, nil) panicked: %v", rec)
		}
	}()
	r := newBodyRequest(t, "application/json", `{"name":"notes"}`)
	checkProblem(t, httpx.DecodeJSON(r, nil), httpx.CodeInvalidArgument, "")
}

func TestDecodeJSONIsReusableAcrossRequests(t *testing.T) {
	// Same helper, one good and one bad request: no cross-request state.
	var v sampleBody
	if err := httpx.DecodeJSON(newBodyRequest(t, "application/json", `{"name":"one"}`), &v); err != nil {
		t.Fatalf("first DecodeJSON = %v", err)
	}
	if v.Name != "one" {
		t.Fatalf("first decoded = %+v", v)
	}
	checkProblem(t, httpx.DecodeJSON(newBodyRequest(t, "application/json", `{bad}`), &v), httpx.CodeInvalidArgument, "invalid JSON body")
	if err := httpx.DecodeJSON(newBodyRequest(t, "application/json", `{"ttl":9}`), &v); err != nil {
		t.Fatalf("third DecodeJSON = %v", err)
	}
	if v.TTL != 9 {
		t.Errorf("third decoded = %+v", v)
	}
}

// --------------------------------------------------------------------------- Limit

func TestLimit(t *testing.T) {
	cases := []struct {
		name  string
		query string
		want  int
	}{
		{"no query at all", "", 50},
		{"other param only", "cursor=abc", 50},
		{"explicit default", "limit=50", 50},
		{"small", "limit=1", 1},
		{"mid", "limit=25", 25},
		{"at max", "limit=100", 100},
		{"over max clamps", "limit=101", 100},
		{"way over max clamps", "limit=999999", 100},
		{"zero falls back", "limit=0", 50},
		{"negative falls back", "limit=-7", 50},
		{"empty value falls back", "limit=", 50},
		{"not a number falls back", "limit=all", 50},
		{"garbage falls back", "limit=5;drop", 50}, // "5" is not a full token but Sscanf accepts the prefix
		{"float truncates", "limit=12.9", 12},
		{"leading plus", "limit=%2B20", 20},
		{"leading space", "limit=%207", 7},
		{"leading zeros", "limit=007", 7},
		{"hex prefix stops at x", "limit=0x10", 50}, // parses 0, then the >0 guard falls back
		{"binary prefix falls back", "limit=0b101", 50},
		{"octal slash prefix falls back", "limit=0o17", 50},
		{"leading zero is decimal", "limit=017", 17},
		{"long zeros parse", "limit=000000000000000000005", 5},
		{"float at max", "limit=100.0", 100},
		{"int64 max clamps", "limit=9223372036854775807", 100},
		{"plus sign becomes a space", "limit=+20", 20}, // url decoding yields " 20", which Sscanf skips
		{"trailing space ok", "limit=2%20", 2},
		{"tab prefix ok", "limit=%099", 9},
		{"scientific", "limit=1e3", 1},
		{"out of range falls back", "limit=999999999999999999999999", 50},
		{"first value wins", "limit=5&limit=7", 5},
		{"repeated over max clamps", "limit=500&limit=2", 100},
		{"encoded", "limit=%31%35", 15},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := httpx.Limit(limitRequest(t, tc.query)); got != tc.want {
				t.Errorf("Limit(?%s) = %d, want %d", tc.query, got, tc.want)
			}
		})
	}
}

func TestLimitRequestWithoutQuery(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/api/v1/apps", nil)
	r.URL.RawQuery = ""
	if got := httpx.Limit(r); got != 50 {
		t.Errorf("Limit = %d, want the default 50", got)
	}
}

func TestLimitIsPure(t *testing.T) {
	r := limitRequest(t, "limit=37&cursor=zz")
	if got := httpx.Limit(r); got != 37 {
		t.Fatalf("Limit = %d, want 37", got)
	}
	if r.URL.Query().Get("limit") != "37" || r.URL.Query().Get("cursor") != "zz" {
		t.Errorf("Limit mutated the request URL: %s", r.URL.RawQuery)
	}
	if httpx.Limit(r) != 37 {
		t.Error("Limit should be repeatable")
	}
}

func TestLimitNeverReturnsBelowOneOrAboveMax(t *testing.T) {
	// Property-ish sweep over the shapes a hostile client can send.
	for _, s := range []string{"", " ", "-", "--", "1-", "0", "00", "+0", " 1", "\t9", "2 ", "١٢", "9223372036854775807", "1e10", "0b101", "000000000000000000005", "NULL", "%31"} {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/apps", nil)
		r.URL.RawQuery = "limit=" + s
		got := httpx.Limit(r)
		if got < 1 || got > 100 {
			t.Errorf("Limit(?limit=%s) = %d, want 1..100", s, got)
		}
	}
}
