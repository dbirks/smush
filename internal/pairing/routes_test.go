package pairing

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/dbirks/smush/internal/devices"
	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/testutil"
	"github.com/go-jose/go-jose/v4"
)

// HTTP-surface tests for routes.go. internal/api cannot be imported from this package (it
// imports pairing), so the mount below reproduces what api.wrapRoute does for these routes:
// patterns registered under /api/v1, the body limit from Route.MaxBody applied with
// http.MaxBytesReader, the actor for Route.Auth/Route.Scope attached to the context, and
// handler errors rendered through httpx.WriteError.

// pollRouteURL is the absolute URL handlePoll derives via devices.RequestURL: httptest gives
// an https target a TLS connection state, so the scheme is https and the host is the URL host
// (the same URL the DPoP proofs in pairing_test.go are signed for).
const pollRouteURL = "https://example.test/api/v1/enrollments/poll"

// routeServer serves one Service's Routes() with the api mounting semantics.
type routeServer struct {
	t *testing.T
	// clk is the injected clock (advance it to move past poll intervals).
	clk *testutil.Clock
	// actor is the actor the auth middleware attaches on a non-AuthNone route; nil means
	// anonymous.
	actor *httpx.Actor
	svc   *Service
	h     http.Handler
}

func newRouteServer(t *testing.T, actor *httpx.Actor) *routeServer {
	t.Helper()
	db := testutil.DB(t)
	clk := testutil.NewClock()
	svc := New(db, devices.New(db, clk.Now), testTrust{}, clk.Now)
	rs := &routeServer{t: t, clk: clk, actor: actor, svc: svc}
	mux := http.NewServeMux()
	for _, rt := range svc.Routes() {
		route := rt
		mux.Handle(route.Method+" /api/v1"+route.Pattern, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// 1. Body limit: Route.MaxBody, api default 1 MiB when unset.
			maxBody := route.MaxBody
			if maxBody <= 0 {
				maxBody = 1 << 20
			}
			if r.Body != nil {
				r.Body = http.MaxBytesReader(w, r.Body, maxBody)
			}
			// 2. Authentication + authorization for the route's Auth/Scope.
			if route.Auth != httpx.AuthNone {
				a := rs.actor
				if a == nil {
					a = &httpx.Actor{Kind: httpx.ActorAnonymous}
				}
				if a.Kind != httpx.ActorAdmin {
					httpx.WriteError(w, r, httpx.Errorf(httpx.CodeUnauthenticated, "admin authentication required"))
					return
				}
				if route.Scope != "" && !a.HasScope(route.Scope) {
					httpx.WriteError(w, r, httpx.Errorf(httpx.CodeForbidden, "missing required scope %q", route.Scope))
					return
				}
				r = r.WithContext(httpx.WithActor(r.Context(), a))
			}
			// 3. Handler, with errors rendered like the api does.
			if err := route.Handler(w, r); err != nil {
				httpx.WriteError(w, r, err)
			}
		}))
	}
	rs.h = mux
	return rs
}

// call serves req and returns the recorded response.
func (rs *routeServer) call(req *http.Request) *httptest.ResponseRecorder {
	rs.t.Helper()
	rec := httptest.NewRecorder()
	rs.h.ServeHTTP(rec, req)
	return rec
}

// enroll performs a successful POST /enrollments from remoteAddr and returns the response.
func (rs *routeServer) enroll(t *testing.T, key *ecdsa.PrivateKey, remoteAddr string) *CreateEnrollmentResponse {
	t.Helper()
	req := createRequest(t, key, remoteAddr, "")
	rec := rs.call(req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /enrollments = %d, want 201: %s", rec.Code, rec.Body)
	}
	var res CreateEnrollmentResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil {
		t.Fatalf("create body %s: %v", rec.Body, err)
	}
	if res.EnrollmentID == "" || res.DeviceCode == "" || res.UserPhrase == "" {
		t.Fatalf("create response = %+v", res)
	}
	return &res
}

// poll posts body to /enrollments/poll with an optional DPoP proof header.
func (rs *routeServer) poll(t *testing.T, body, proof string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, pollRouteURL, strings.NewReader(body))
	if proof != "" {
		req.Header.Set("DPoP", proof)
	}
	req.Header.Set("Content-Type", "application/json")
	return rs.call(req)
}

// routeProblem decodes the standard error envelope from a response body.
func routeProblem(t *testing.T, rec *httptest.ResponseRecorder) (code, message string, details map[string]any) {
	t.Helper()
	var env struct {
		Error struct {
			Code    string         `json:"code"`
			Message string         `json:"message"`
			Details map[string]any `json:"details"`
		} `json:"error"`
		RequestID string `json:"requestId"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("error envelope %q: %v", rec.Body, err)
	}
	return env.Error.Code, env.Error.Message, env.Error.Details
}

// routeService returns a Service with no HTTP mount (for direct handler calls).
func routeService(t *testing.T) *Service {
	t.Helper()
	db := testutil.DB(t)
	clk := testutil.NewClock()
	return New(db, devices.New(db, clk.Now), testTrust{}, clk.Now)
}

// newRouteKey returns a fresh P-256 enrollment key.
func newRouteKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

// createRequest builds a POST /enrollments request for a given transport address and
// X-Forwarded-For header ("" omits the header).
func createRequest(t *testing.T, key *ecdsa.PrivateKey, remoteAddr, forwardedFor string) *http.Request {
	t.Helper()
	raw, err := json.Marshal(jose.JSONWebKey{Key: &key.PublicKey})
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(CreateEnrollmentRequest{
		PublicJWK: raw, Label: "watch", Platform: "watchos", RuntimeVersion: "1", Nonce: "route-test",
	})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/enrollments", strings.NewReader(string(body)))
	req.RemoteAddr = remoteAddr
	if forwardedFor != "" {
		req.Header.Set("X-Forwarded-For", forwardedFor)
	}
	req.Header.Set("Content-Type", "application/json")
	return req
}

// adminPost builds a POST request to an admin enrollment path.
func adminPost(path string) *http.Request {
	return httptest.NewRequest(http.MethodPost, path, nil)
}

// paddedJSONBody returns a JSON object of exactly size bytes shaped like a create/poll body
// with one padded string field, so a request can be made to overflow a route's MaxBody.
func paddedJSONBody(t *testing.T, prefix, suffix string, size int) string {
	t.Helper()
	pad := size - len(prefix) - len(suffix)
	if pad < 1 {
		t.Fatalf("cannot pad body to %d bytes", size)
	}
	body := prefix + strings.Repeat("a", pad) + suffix
	if len(body) != size {
		t.Fatalf("body is %d bytes, want %d", len(body), size)
	}
	return body
}

func TestEnrollmentRouteTableDeclarations(t *testing.T) {
	svc := routeService(t)
	routes := svc.Routes()
	byKey := map[string]httpx.Route{}
	for _, rt := range routes {
		byKey[rt.Method+" "+rt.Pattern] = rt
	}
	if len(routes) != 6 || len(byKey) != 6 {
		t.Fatalf("got %d routes (%d unique), want 6", len(routes), len(byKey))
	}
	const sixteenKiB = 16 << 10
	for _, want := range []struct {
		key     string
		auth    httpx.Auth
		scope   string
		maxBody int64
	}{
		{"POST /enrollments", httpx.AuthNone, "", sixteenKiB},
		{"POST /enrollments/poll", httpx.AuthNone, "", sixteenKiB},
		{"GET /admin/enrollments", httpx.AuthAdmin, "devices", 0},
		{"POST /admin/enrollments/approve-phrase", httpx.AuthAdmin, "devices", 1 << 10},
		{"POST /admin/enrollments/{id}/approve", httpx.AuthAdmin, "devices", 0},
		{"POST /admin/enrollments/{id}/deny", httpx.AuthAdmin, "devices", 0},
	} {
		rt, ok := byKey[want.key]
		if !ok {
			t.Errorf("route %s missing from Routes()", want.key)
			continue
		}
		if rt.Auth != want.auth {
			t.Errorf("%s Auth = %v, want %v", want.key, rt.Auth, want.auth)
		}
		if rt.Scope != want.scope {
			t.Errorf("%s Scope = %q, want %q", want.key, rt.Scope, want.scope)
		}
		if rt.MaxBody != want.maxBody {
			t.Errorf("%s MaxBody = %d, want %d", want.key, rt.MaxBody, want.maxBody)
		}
		if rt.Root {
			t.Errorf("%s Root = true, want false (must mount under /api/v1)", want.key)
		}
		if rt.Handler == nil {
			t.Errorf("%s has no handler", want.key)
		}
	}
}

// TestEnrollCreateBodyCapRejectsOverLimit drives the 16 KiB cap the two AuthNone routes declare:
// at the cap the handler still runs (and reports its own validation error), one byte over it the
// request is refused with QUOTA, which api maps to HTTP 429.
func TestEnrollCreateBodyCapRejectsOverLimit(t *testing.T) {
	const cap16 = 16 << 10
	rs := newRouteServer(t, nil)
	// A valid create request can never be that long (label/runtimeVersion/nonce are
	// length-bounded and the JWK is strictly validated), so the long bodies pad the nonce.
	// INVALID_ARGUMENT means the cap let the body through and validation rejected it;
	// QUOTA means the cap itself rejected it.
	prefix := `{"publicJwk":{"kty":"EC","crv":"P-256","x":"AAAA","y":"AAAA"},"label":"watch","platform":"watchos","runtimeVersion":"1","nonce":"`
	suffix := `"}`
	for _, tc := range []struct {
		name       string
		size       int
		wantStatus int
		wantCode   string
	}{
		{"one under the cap", cap16 - 1, http.StatusBadRequest, httpx.CodeInvalidArgument},
		{"exactly at the cap", cap16, http.StatusBadRequest, httpx.CodeInvalidArgument},
		{"one over the cap", cap16 + 1, http.StatusTooManyRequests, httpx.CodeQuota},
		{"17 KiB", 17 << 10, http.StatusTooManyRequests, httpx.CodeQuota},
	} {
		body := paddedJSONBody(t, prefix, suffix, tc.size)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/enrollments", strings.NewReader(body))
		req.RemoteAddr = "203.0.113.5:43210"
		req.Header.Set("Content-Type", "application/json")
		rec := rs.call(req)
		if rec.Code != tc.wantStatus {
			t.Errorf("%s: status = %d, want %d: %s", tc.name, rec.Code, tc.wantStatus, rec.Body)
		}
		if code, _, _ := routeProblem(t, rec); code != tc.wantCode {
			t.Errorf("%s: code = %q, want %q", tc.name, code, tc.wantCode)
		}
	}

	// The same 16 KiB cap is declared and enforced on the poll endpoint.
	pollPrefix := `{"deviceCode":"`
	rec := rs.poll(t, paddedJSONBody(t, pollPrefix, `"}`, cap16+1), "garbage")
	if code, _, _ := routeProblem(t, rec); rec.Code != http.StatusTooManyRequests || code != httpx.CodeQuota {
		t.Errorf("oversized poll = %d code %q, want 429/QUOTA: %s", rec.Code, code, rec.Body)
	}

	// approve-phrase carries its own 1 KiB cap; the body limit is applied before the handler
	// can read it, but the route is admin-only so an admin actor is needed to get as far as
	// the body read.
	rsAdmin := newRouteServer(t, adminDevicesActor())
	req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/enrollments/approve-phrase",
		strings.NewReader(paddedJSONBody(t, `{"phrase":"`, `"}`, (1<<10)+1)))
	rec = rsAdmin.call(req)
	if code, _, _ := routeProblem(t, rec); rec.Code != http.StatusTooManyRequests || code != httpx.CodeQuota {
		t.Errorf("oversized approve-phrase = %d code %q, want 429/QUOTA: %s", rec.Code, code, rec.Body)
	}
	// And an anonymous caller never reaches that body read at all.
	rec = rs.call(httptest.NewRequest(http.MethodPost, "/api/v1/admin/enrollments/approve-phrase",
		strings.NewReader(`{"phrase":"alpha bravo charlie delta"}`)))
	if code, _, _ := routeProblem(t, rec); rec.Code != http.StatusUnauthorized || code != httpx.CodeUnauthenticated {
		t.Errorf("anonymous approve-phrase = %d code %q, want 401/UNAUTHENTICATED", rec.Code, code)
	}
}

// TestEnrollPollPendingAnswers400Conflict covers the deliberate deviation in handlePoll: a
// pending or too-fast enrollment answers HTTP 400 carrying error.code CONFLICT (428 has no
// mapping in the problem status table) with the OAuth state in details.
func TestEnrollPollPendingAnswers400Conflict(t *testing.T) {
	rs := newRouteServer(t, nil)
	key := newRouteKey(t)
	created := rs.enroll(t, key, "203.0.113.9:5555")

	for i, tc := range []struct {
		state string
		msg   string
	}{
		{"authorization_pending", "enrollment is pending approval"},
		{"slow_down", "polling too fast; wait for the interval"},
	} {
		rec := rs.poll(t, fmt.Sprintf(`{"deviceCode":%q}`, created.DeviceCode),
			testProof(t, key, rs.clk.Now(), fmt.Sprintf("route-poll-%d", i)))
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("poll %s = %d, want 400: %s", tc.state, rec.Code, rec.Body)
		}
		code, msg, details := routeProblem(t, rec)
		if code != httpx.CodeConflict {
			t.Errorf("poll %s code = %q, want CONFLICT", tc.state, code)
		}
		if msg != tc.msg {
			t.Errorf("poll %s message = %q, want %q", tc.state, msg, tc.msg)
		}
		if details["state"] != tc.state {
			t.Errorf("poll %s details = %v, want state %q", tc.state, details, tc.state)
		}
	}
}

// TestEnrollPollMalformedInput covers the 400 answers for bad poll input: malformed and
// strictly-rejected JSON, a missing/empty deviceCode, and a missing or garbage DPoP proof
// (uniform INVALID_ARGUMENT, no hint about whether the device code exists).
func TestEnrollPollMalformedInput(t *testing.T) {
	rs := newRouteServer(t, nil)
	key := newRouteKey(t)
	created := rs.enroll(t, key, "203.0.113.10:5555")
	good := fmt.Sprintf(`{"deviceCode":%q}`, created.DeviceCode)
	// The uniform public answer for anything that fails at the proof/lookup step (M3-003):
	// identical for a missing proof, a garbage proof, a wrong code and a wrong key, so the
	// response never confirms that a suspected device code exists.
	const uniform = "invalid device code or proof"

	for _, tc := range []struct {
		name     string
		body     string
		proof    string
		wantCode string
		wantMsg  string
	}{
		{"not JSON", `nope`, "x", httpx.CodeInvalidArgument, "invalid JSON body"},
		{"empty body", ``, "x", httpx.CodeInvalidArgument, "invalid JSON body"},
		{"unknown field", `{"deviceCode":"x","admin":true}`, "x", httpx.CodeInvalidArgument, "invalid JSON body"},
		{"trailing data", good + "{}", "x", httpx.CodeInvalidArgument, "trailing data"},
		{"array body", `[]`, "x", httpx.CodeInvalidArgument, "invalid JSON body"},
		{"missing deviceCode", `{}`, "x", httpx.CodeInvalidArgument, "deviceCode is required"},
		{"empty deviceCode", `{"deviceCode":""}`, "x", httpx.CodeInvalidArgument, "deviceCode is required"},
		{"no DPoP header", good, "", httpx.CodeInvalidArgument, uniform},
		{"garbage DPoP header", good, "garbage", httpx.CodeInvalidArgument, uniform},
		{"unknown deviceCode, valid proof", `{"deviceCode":"not-a-real-device-code"}`,
			testProof(t, key, rs.clk.Now(), "route-malformed-unknown"), httpx.CodeInvalidArgument, uniform},
	} {
		rec := rs.poll(t, tc.body, tc.proof)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400: %s", tc.name, rec.Code, rec.Body)
		}
		code, msg, _ := routeProblem(t, rec)
		if code != tc.wantCode {
			t.Errorf("%s: code = %q, want %q", tc.name, code, tc.wantCode)
		}
		if !strings.Contains(msg, tc.wantMsg) {
			t.Errorf("%s: message = %q, want it to contain %q", tc.name, msg, tc.wantMsg)
		}
	}
}

// TestEnrollPollDecidedStates polls enrollments that are no longer pending: a denied enrollment
// answers DENIED (403), a redeemed one INVALID_ARGUMENT/expired_token, and approve/deny of an
// already-decided enrollment answers CONFLICT (409).
func TestEnrollPollDecidedStates(t *testing.T) {
	rs := newRouteServer(t, adminDevicesActor())
	key := newRouteKey(t)
	created := rs.enroll(t, key, "203.0.113.11:5555")

	// One poll to record last_poll_at, then move past the poll interval.
	if rec := rs.poll(t, fmt.Sprintf(`{"deviceCode":%q}`, created.DeviceCode),
		testProof(t, key, rs.clk.Now(), "route-decided-0")); rec.Code != http.StatusBadRequest {
		t.Fatalf("first poll = %d, want 400: %s", rec.Code, rec.Body)
	}
	rs.clk.Advance(PollInterval)

	// Denied: 403 DENIED (not CONFLICT), and a second deny is CONFLICT.
	rec := rs.call(adminPost("/api/v1/admin/enrollments/" + created.EnrollmentID + "/deny"))
	if rec.Code != http.StatusOK {
		t.Fatalf("deny = %d, want 200: %s", rec.Code, rec.Body)
	}
	rec = rs.poll(t, fmt.Sprintf(`{"deviceCode":%q}`, created.DeviceCode),
		testProof(t, key, rs.clk.Now(), "route-decided-1"))
	code, _, _ := routeProblem(t, rec)
	// DENIED (403), not the pending CONFLICT: a decided enrollment is not retriable.
	if rec.Code != http.StatusForbidden || code != httpx.CodeDenied {
		t.Errorf("poll after deny = %d code %q, want 403/DENIED: %s", rec.Code, code, rec.Body)
	}
	rec = rs.call(adminPost("/api/v1/admin/enrollments/" + created.EnrollmentID + "/deny"))
	code, _, _ = routeProblem(t, rec)
	if rec.Code != http.StatusConflict || code != httpx.CodeConflict {
		t.Errorf("deny twice = %d code %q, want 409/CONFLICT: %s", rec.Code, code, rec.Body)
	}
	// Deny then approve the same (already denied) enrollment: also CONFLICT.
	rec = rs.call(adminPost("/api/v1/admin/enrollments/" + created.EnrollmentID + "/approve"))
	code, _, _ = routeProblem(t, rec)
	if rec.Code != http.StatusConflict || code != httpx.CodeConflict {
		t.Errorf("approve after deny = %d code %q, want 409/CONFLICT: %s", rec.Code, code, rec.Body)
	}

	// Approve a fresh enrollment, poll it (redeem), then approve/poll it again.
	key2 := newRouteKey(t)
	created2 := rs.enroll(t, key2, "203.0.113.12:5555")
	rec = rs.call(adminPost("/api/v1/admin/enrollments/" + created2.EnrollmentID + "/approve"))
	if rec.Code != http.StatusOK {
		t.Fatalf("approve = %d, want 200: %s", rec.Code, rec.Body)
	}
	rec = rs.poll(t, fmt.Sprintf(`{"deviceCode":%q}`, created2.DeviceCode),
		testProof(t, key2, rs.clk.Now(), "route-decided-2"))
	if rec.Code != http.StatusOK {
		t.Fatalf("approved poll = %d, want 200: %s", rec.Code, rec.Body)
	}
	var tokens struct {
		DeviceID     string `json:"deviceId"`
		AccessToken  string `json:"accessToken"`
		RefreshToken string `json:"refreshToken"`
		TokenType    string `json:"tokenType"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &tokens); err != nil {
		t.Fatalf("token body %s: %v", rec.Body, err)
	}
	if tokens.DeviceID == "" || tokens.AccessToken == "" || tokens.RefreshToken == "" {
		t.Errorf("redeemed token pair incomplete: %+v", tokens)
	}
	// Second approve (no longer pending): CONFLICT. Second poll (redeemed): the expired_token
	// answer, never a second token pair.
	rec = rs.call(adminPost("/api/v1/admin/enrollments/" + created2.EnrollmentID + "/approve"))
	code, _, _ = routeProblem(t, rec)
	if rec.Code != http.StatusConflict || code != httpx.CodeConflict {
		t.Errorf("approve after redeem = %d code %q, want 409/CONFLICT: %s", rec.Code, code, rec.Body)
	}
	rec = rs.poll(t, fmt.Sprintf(`{"deviceCode":%q}`, created2.DeviceCode),
		testProof(t, key2, rs.clk.Now(), "route-decided-3"))
	code, _, details := routeProblem(t, rec)
	if rec.Code != http.StatusBadRequest || code != httpx.CodeInvalidArgument || details["state"] != "expired_token" {
		t.Errorf("poll after redeem = %d code %q details %v, want 400/INVALID_ARGUMENT/expired_token: %s",
			rec.Code, code, details, rec.Body)
	}
}

// TestAdminHandlersRequireAuth asserts the handlers' own adminActor gate (defence in depth behind
// the api middleware): only an admin actor holding the devices scope gets as far as the
// enrollment lookup, for approve, deny, approve-phrase and list alike.
func TestAdminHandlersRequireAuth(t *testing.T) {
	svc := routeService(t)
	handlers := map[string]func(http.ResponseWriter, *http.Request) error{
		"approve":        svc.handleApprove,
		"deny":           svc.handleDeny,
		"approve-phrase": svc.handleApprovePhrase,
		"list":           svc.handleList,
	}
	unknown := "enrollment-does-not-exist"
	for name, handler := range handlers {
		for _, tc := range []struct {
			name       string
			actor      *httpx.Actor
			wantStatus int
			wantCode   string
		}{
			{"no actor in context", nil, http.StatusUnauthorized, httpx.CodeUnauthenticated},
			{"anonymous", &httpx.Actor{Kind: httpx.ActorAnonymous}, http.StatusUnauthorized, httpx.CodeUnauthenticated},
			{"device", &httpx.Actor{Kind: httpx.ActorDevice, ID: "dev-1"}, http.StatusUnauthorized, httpx.CodeUnauthenticated},
			{"admin without scopes", &httpx.Actor{Kind: httpx.ActorAdmin, ID: "adm-1"}, http.StatusForbidden, httpx.CodeForbidden},
			{"admin with another scope", &httpx.Actor{Kind: httpx.ActorAdmin, ID: "adm-1", Scopes: []string{"apps"}}, http.StatusForbidden, httpx.CodeForbidden},
			{"admin with devices", adminDevicesActor(), 0, ""},
			{"admin superscope", &httpx.Actor{Kind: httpx.ActorAdmin, ID: "adm-1", Scopes: []string{"admin"}}, 0, ""},
		} {
			req := httptest.NewRequest(http.MethodPost, "/api/v1/admin/enrollments/"+unknown+"/"+name, nil)
			if name == "list" {
				req = httptest.NewRequest(http.MethodGet, "/api/v1/admin/enrollments", nil)
			}
			if name == "approve-phrase" {
				req = httptest.NewRequest(http.MethodPost, "/api/v1/admin/enrollments/approve-phrase",
					strings.NewReader(`{"phrase":"alpha bravo charlie delta"}`))
			}
			req.SetPathValue("id", unknown)
			if tc.actor != nil {
				req = req.WithContext(httpx.WithActor(req.Context(), tc.actor))
			}
			rec := httptest.NewRecorder()
			err := handler(rec, req)
			if tc.wantStatus == 0 {
				// Authorized: the gate passed, so any failure must be about the enrollment
				// itself, never about authentication.
				if rec.Code == http.StatusUnauthorized || rec.Code == http.StatusForbidden {
					t.Errorf("%s/%s: allowed actor refused with %d %v", name, tc.name, rec.Code, err)
				}
				continue
			}
			p, ok := err.(*httpx.Problem)
			if !ok || p.Code != tc.wantCode || httpx.Status(p.Code) != tc.wantStatus {
				t.Errorf("%s/%s: err = %v (status %d), want %d/%s", name, tc.name, err, rec.Code, tc.wantStatus, tc.wantCode)
			}
		}
	}
}

// TestAdminRoutesRejectNonAdminThroughMount checks the declared table end to end: mounting
// Routes() and calling it as a non-admin always yields 401 (no devices scope) or 403
// (admin without the scope) on all four admin routes.
func TestAdminRoutesRejectNonAdminThroughMount(t *testing.T) {
	for _, tc := range []struct {
		name       string
		actor      *httpx.Actor
		wantStatus int
		wantCode   string
	}{
		{"anonymous", &httpx.Actor{Kind: httpx.ActorAnonymous}, http.StatusUnauthorized, httpx.CodeUnauthenticated},
		{"device", &httpx.Actor{Kind: httpx.ActorDevice, ID: "dev-1"}, http.StatusUnauthorized, httpx.CodeUnauthenticated},
		{"admin without devices", &httpx.Actor{Kind: httpx.ActorAdmin, ID: "adm-1", Scopes: []string{"apps"}}, http.StatusForbidden, httpx.CodeForbidden},
	} {
		rs := newRouteServer(t, tc.actor)
		rec := rs.call(httptest.NewRequest(http.MethodGet, "/api/v1/admin/enrollments", nil))
		code, _, _ := routeProblem(t, rec)
		if rec.Code != tc.wantStatus || code != tc.wantCode {
			t.Errorf("%s: list = %d code %q, want %d/%q: %s", tc.name, rec.Code, code, tc.wantStatus, tc.wantCode, rec.Body)
		}
		for _, path := range []string{
			"/api/v1/admin/enrollments/enr-1/approve",
			"/api/v1/admin/enrollments/enr-1/deny",
			"/api/v1/admin/enrollments/approve-phrase",
		} {
			rec = rs.call(adminPost(path))
			code, _, _ = routeProblem(t, rec)
			if rec.Code != tc.wantStatus || code != tc.wantCode {
				t.Errorf("%s: POST %s = %d code %q, want %d/%q", tc.name, path, rec.Code, code, tc.wantStatus, tc.wantCode)
			}
		}
	}
}

// TestAdminApproveDenyAndListOverHTTP walks the admin surface through the mount: approve, deny,
// phrase approval and listing (empty results are [] and never null).
func TestAdminApproveDenyAndListOverHTTP(t *testing.T) {
	rs := newRouteServer(t, adminDevicesActor())
	key := newRouteKey(t)
	created := rs.enroll(t, key, "203.0.113.20:5555")

	// The enrollment shows up in the pending list with the client IP the handler recorded.
	rec := rs.call(httptest.NewRequest(http.MethodGet, "/api/v1/admin/enrollments", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("list = %d, want 200: %s", rec.Code, rec.Body)
	}
	var items []EnrollmentView
	if err := json.Unmarshal(rec.Body.Bytes(), &items); err != nil {
		t.Fatalf("list body %s: %v", rec.Body, err)
	}
	if len(items) != 1 || items[0].ID != created.EnrollmentID || items[0].ClientIP != "203.0.113.20" {
		t.Fatalf("list = %+v, want the one pending enrollment with clientIp 203.0.113.20", items)
	}

	// Approve by id: the view comes back and the pending list empties to [].
	rec = rs.call(adminPost("/api/v1/admin/enrollments/" + created.EnrollmentID + "/approve"))
	if rec.Code != http.StatusOK {
		t.Fatalf("approve = %d, want 200: %s", rec.Code, rec.Body)
	}
	var view EnrollmentView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatalf("approve body %s: %v", rec.Body, err)
	}
	if view.ID != created.EnrollmentID || view.Fingerprint == "" || view.Label != "watch" {
		t.Errorf("approve view = %+v", view)
	}
	rec = rs.call(httptest.NewRequest(http.MethodGet, "/api/v1/admin/enrollments", nil))
	if body := strings.TrimSpace(rec.Body.String()); body != "[]" {
		t.Errorf("pending list body = %q, want an empty JSON array", rec.Body.String())
	}
	rec = rs.call(httptest.NewRequest(http.MethodGet, "/api/v1/admin/enrollments?state=approved", nil))
	if err := json.Unmarshal(rec.Body.Bytes(), &items); err != nil || len(items) != 1 || items[0].ID != created.EnrollmentID {
		t.Errorf("approved list = %v (err %v)", items, err)
	}
	// Unknown states are rejected; unknown ids are NOT_FOUND.
	rec = rs.call(httptest.NewRequest(http.MethodGet, "/api/v1/admin/enrollments?state=bogus", nil))
	if code, _, _ := routeProblem(t, rec); rec.Code != http.StatusBadRequest || code != httpx.CodeInvalidArgument {
		t.Errorf("bad state = %d code %q, want 400/INVALID_ARGUMENT", rec.Code, code)
	}
	rec = rs.call(adminPost("/api/v1/admin/enrollments/enr-does-not-exist/approve"))
	if code, _, _ := routeProblem(t, rec); rec.Code != http.StatusNotFound || code != httpx.CodeNotFound {
		t.Errorf("approve unknown id = %d code %q, want 404/NOT_FOUND", rec.Code, code)
	}

	// Phrase approval is the other admin path to the same state change.
	key2 := newRouteKey(t)
	created2 := rs.enroll(t, key2, "203.0.113.21:5555")
	rec = rs.call(httptest.NewRequest(http.MethodPost, "/api/v1/admin/enrollments/approve-phrase",
		strings.NewReader(fmt.Sprintf(`{"phrase":%q}`, created2.UserPhrase))))
	if rec.Code != http.StatusOK {
		t.Fatalf("approve-phrase = %d, want 200: %s", rec.Code, rec.Body)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil || view.ID != created2.EnrollmentID {
		t.Fatalf("approve-phrase body %s (view %+v, err %v)", rec.Body, view, err)
	}
	rec = rs.call(httptest.NewRequest(http.MethodPost, "/api/v1/admin/enrollments/approve-phrase",
		strings.NewReader(`{"phrase":"zebra apple lemon mango"}`)))
	if code, _, _ := routeProblem(t, rec); rec.Code != http.StatusNotFound || code != httpx.CodeNotFound {
		t.Errorf("wrong phrase = %d code %q, want 404/NOT_FOUND", rec.Code, code)
	}
	rec = rs.call(httptest.NewRequest(http.MethodPost, "/api/v1/admin/enrollments/approve-phrase",
		strings.NewReader(`{"phrase":""}`)))
	if code, _, _ := routeProblem(t, rec); rec.Code != http.StatusBadRequest || code != httpx.CodeInvalidArgument {
		t.Errorf("empty phrase = %d code %q, want 400/INVALID_ARGUMENT", rec.Code, code)
	}

	// Deny a third enrollment: it leaves pending and shows under state=denied.
	key3 := newRouteKey(t)
	created3 := rs.enroll(t, key3, "203.0.113.22:5555")
	rec = rs.call(adminPost("/api/v1/admin/enrollments/" + created3.EnrollmentID + "/deny"))
	if rec.Code != http.StatusOK {
		t.Fatalf("deny = %d, want 200: %s", rec.Code, rec.Body)
	}
	rec = rs.call(httptest.NewRequest(http.MethodGet, "/api/v1/admin/enrollments?state=denied", nil))
	if err := json.Unmarshal(rec.Body.Bytes(), &items); err != nil || len(items) != 1 || items[0].ID != created3.EnrollmentID {
		t.Errorf("denied list = %v (err %v)", items, err)
	}
}

// TestRequestIPIgnoresForwardedFor pins the enrollment rate-limit bucket key: requestIP takes the
// host part of RemoteAddr and never trusts X-Forwarded-For, so a spoofed header cannot rotate the
// per-source throttle — not even with TrustProxy on, which only feeds the DPoP htu scheme via
// devices.RequestURL.
func TestRequestIPIgnoresForwardedFor(t *testing.T) {
	for _, tc := range []struct {
		remoteAddr string
		forwarded  string
		want       string
	}{
		{"203.0.113.7:5555", "", "203.0.113.7"},
		{"203.0.113.7:5555", "198.51.100.8", "203.0.113.7"},
		{"203.0.113.7:5555", "198.51.100.8, 203.0.113.9", "203.0.113.7"},
		{"203.0.113.7:5555", "198.51.100.8:9999", "203.0.113.7"},
		{"203.0.113.7:5555", "evil.example", "203.0.113.7"},
		{"203.0.113.7:5555", "unknown", "203.0.113.7"},
		{"198.51.100.8", "203.0.113.7", "198.51.100.8"}, // no port: SplitHostPort fails, RemoteAddr verbatim
		{"[2001:db8::1]:8080", "203.0.113.7", "2001:db8::1"},
		{"2001:db8::1", "", "2001:db8::1"},
		{"", "", ""},
		{"not-an-address:80:x", "203.0.113.7", "not-an-address:80:x"},
	} {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/enrollments", nil)
		req.RemoteAddr = tc.remoteAddr
		if tc.forwarded != "" {
			req.Header.Set("X-Forwarded-For", tc.forwarded)
		}
		// requestIP takes only the request: neither the header nor Service.TrustProxy can
		// change the answer, so a forged header never moves the rate-limit bucket.
		if got := requestIP(req); got != tc.want {
			t.Errorf("requestIP(RemoteAddr=%q, XFF=%q) = %q, want %q",
				tc.remoteAddr, tc.forwarded, got, tc.want)
		}
	}

	// Through the handler: the bucket key stored for the enrollment is the RemoteAddr host, and
	// a rotating X-Forwarded-For chain does not buy extra attempts.
	rs := newRouteServer(t, nil)
	rs.svc.TrustProxy = true
	for i := 0; i < MaxEnrollmentsPerIP; i++ {
		req := createRequest(t, newRouteKey(t), "198.51.100.99:1000", fmt.Sprintf("203.0.113.%d", 10+i))
		if rec := rs.call(req); rec.Code != http.StatusCreated {
			t.Fatalf("create %d = %d, want 201: %s", i, rec.Code, rec.Body)
		}
	}
	rec := rs.call(createRequest(t, newRouteKey(t), "198.51.100.99:1000", "203.0.113.99"))
	if code, _, _ := routeProblem(t, rec); rec.Code != http.StatusTooManyRequests || code != httpx.CodeQuota {
		t.Errorf("create past the per-IP limit with a forged XFF = %d code %q, want 429/QUOTA: %s", rec.Code, code, rec.Body)
	}
	rows, err := rs.svc.db.Query(`SELECT client_ip FROM enrollments WHERE client_ip != '' ORDER BY created_at, id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var ips []string
	for rows.Next() {
		var ip string
		if err := rows.Scan(&ip); err != nil {
			t.Fatal(err)
		}
		ips = append(ips, ip)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(ips) != MaxEnrollmentsPerIP {
		t.Fatalf("stored %d client_ip values, want %d: %v", len(ips), MaxEnrollmentsPerIP, ips)
	}
	for _, ip := range ips {
		if ip != "198.51.100.99" {
			t.Errorf("stored client_ip = %q, want the RemoteAddr host 198.51.100.99 (X-Forwarded-For must be ignored)", ip)
		}
	}
}
