package permissions

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/audit"
	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/testutil"
)

func testService(t *testing.T) (*Service, *fakeAudit, time.Time) {
	t.Helper()
	db := testutil.DB(t)
	for _, q := range []string{
		`INSERT INTO apps (id,app_key,slug,display_name,status,created_at,updated_at) VALUES ('app','example.fake','fake','Fake','active','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`,
		`INSERT INTO devices (id,label,platform,jwk_thumbprint,public_jwk,runtime_version,status,created_at) VALUES ('device','Device','ios','fake-device','{}','1','active','2026-01-01T00:00:00Z'), ('other','Other','ios','fake-other','{}','1','active','2026-01-01T00:00:00Z')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	reg, err := LoadEmbedded()
	if err != nil {
		t.Fatal(err)
	}
	clk := testutil.NewClock()
	a := &fakeAudit{}
	return New(db, reg, a, clk.Now), a, clk.Now()
}

func TestAuthorizeIntersection(t *testing.T) {
	type grantSpec struct {
		device, capability, decision string
		expired, revoked             bool
	}
	cases := []struct {
		name, method, platform, reason string
		requested                      []string
		grants                         []grantSpec
		allowed                        bool
	}{
		{name: "not requested", method: "navigation.openApp", platform: "ios", grants: []grantSpec{{decision: "allow"}}, reason: "not-requested"},
		{name: "no grant", method: "navigation.openApp", platform: "ios", requested: []string{"launcher"}, reason: "no-grant"},
		{name: "app grant requested by method", method: "navigation.openApp", platform: "ios", requested: []string{"navigation.openApp"}, grants: []grantSpec{{decision: "allow"}}, allowed: true, reason: "granted"},
		{name: "method grant requested by grant", method: "navigation.openApp", platform: "ios", requested: []string{"launcher"}, grants: []grantSpec{{capability: "navigation.openApp", decision: "allow"}}, allowed: true, reason: "granted"},
		{name: "device grant", method: "navigation.openApp", platform: "ios", requested: []string{"launcher"}, grants: []grantSpec{{device: "device", decision: "allow"}}, allowed: true, reason: "granted"},
		{name: "other device grant", method: "navigation.openApp", platform: "ios", requested: []string{"launcher"}, grants: []grantSpec{{device: "other", decision: "allow"}}, reason: "no-grant"},
		{name: "device deny overrides app allow", method: "navigation.openApp", platform: "ios", requested: []string{"launcher"}, grants: []grantSpec{{decision: "allow"}, {device: "device", decision: "deny"}}, reason: "denied"},
		{name: "app deny overrides device allow", method: "navigation.openApp", platform: "ios", requested: []string{"launcher"}, grants: []grantSpec{{decision: "deny"}, {device: "device", decision: "allow"}}, reason: "denied"},
		{name: "expired grant", method: "navigation.openApp", platform: "ios", requested: []string{"launcher"}, grants: []grantSpec{{decision: "allow", expired: true}}, reason: "expired"},
		{name: "expired deny ignored", method: "navigation.openApp", platform: "ios", requested: []string{"launcher"}, grants: []grantSpec{{decision: "deny", expired: true}, {decision: "allow"}}, allowed: true, reason: "granted"},
		{name: "revoked grant", method: "navigation.openApp", platform: "ios", requested: []string{"launcher"}, grants: []grantSpec{{decision: "allow", revoked: true}}, reason: "no-grant"},
		{name: "unsupported target", method: "navigation.openApp", platform: "unsupported", requested: []string{"launcher"}, grants: []grantSpec{{decision: "allow"}}, reason: "unsupported-target"},
		{name: "null grant always allowed", method: "device.info", platform: "ios", allowed: true, reason: "always-allowed"},
		{name: "null grant unsupported target", method: "device.info", platform: "unsupported", reason: "unsupported-target"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, a, now := testService(t)
			ctx := context.Background()
			for _, spec := range tc.grants {
				var dev *string
				if spec.device != "" {
					dev = &spec.device
				}
				var expiry *time.Time
				if spec.expired {
					v := now
					expiry = &v
				}
				cap := spec.capability
				if cap == "" {
					cap = "launcher"
				}
				g, err := s.Grant(ctx, "app", dev, cap, spec.decision, nil, expiry, "fake-admin")
				if err != nil {
					t.Fatal(err)
				}
				if spec.revoked {
					if err := s.Revoke(ctx, g.ID); err != nil {
						t.Fatal(err)
					}
				}
			}
			a.events = nil
			d, err := s.Authorize(ctx, "app", "device", tc.platform, tc.requested, tc.method, 1)
			if d.Allowed != tc.allowed || d.Reason != tc.reason {
				t.Fatalf("decision = %+v, error = %v", d, err)
			}
			if tc.allowed {
				if err != nil || len(a.events) != 0 {
					t.Fatalf("allowed: error %v, audit %+v", err, a.events)
				}
				return
			}
			var p *httpx.Problem
			if !errors.As(err, &p) || p.Code != httpx.CodeDenied || !reflect.DeepEqual(p.Details, map[string]any{"method": tc.method, "reason": tc.reason}) {
				t.Fatalf("problem = %#v", err)
			}
			if len(a.events) != 1 {
				t.Fatalf("audit = %+v", a.events)
			}
			e := a.events[0]
			if e.Action != "capability.denied" || e.Outcome != audit.Denied || e.Target != "app" || !reflect.DeepEqual(e.Context, map[string]any{"method": tc.method, "reason": tc.reason, "deviceId": "device"}) {
				t.Fatalf("audit = %+v", e)
			}
		})
	}
}

func TestRegistryFailureAndMatrixCoverage(t *testing.T) {
	s, a, _ := testService(t)
	m, err := s.reg.Get("navigation.openApp", 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, id, code, reason string
		version                int
	}{
		{"unknown", "missing.method", httpx.CodeUnavailable, "unknown-method", 1},
		{"higher version", m.ID, httpx.CodeIncompatible, "incompatible-version", m.Version + 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := s.reg.Get(tc.id, tc.version)
			var p *httpx.Problem
			if !errors.As(err, &p) || p.Code != tc.code {
				t.Fatalf("registry error = %v", err)
			}
			before := len(a.events)
			d, err := s.Authorize(context.Background(), "app", "device", "ios", nil, tc.id, tc.version)
			if !errors.As(err, &p) || p.Code != httpx.CodeDenied || d.Reason != tc.reason || len(a.events) != before+1 || a.events[before].Context["reason"] != tc.reason {
				t.Fatalf("decision = %+v, error = %v, audit = %+v", d, err, a.events)
			}
		})
	}
	methods := s.reg.All()
	matrix, err := s.Matrix(context.Background(), "app", "device", "ios", nil)
	if err != nil || len(methods) != 53 || len(matrix) != 53 {
		t.Fatalf("methods=%d matrix=%d error=%v", len(methods), len(matrix), err)
	}
	for i, m := range methods {
		if matrix[i].Method != m.ID {
			t.Fatalf("matrix[%d] = %s, want %s", i, matrix[i].Method, m.ID)
		}
	}
}

func TestLauncherAuthorization(t *testing.T) {
	s, _, _ := testService(t)
	ctx := context.Background()
	for _, method := range []string{"navigation.openApp", "apps.listInstalled"} {
		t.Run(method, func(t *testing.T) {
			d, err := s.Authorize(ctx, "app", "device", "ios", []string{"launcher"}, method, 1)
			if err == nil || d.Reason != "no-grant" {
				t.Fatalf("before grant: %+v %v", d, err)
			}
		})
	}
	if _, err := s.Grant(ctx, "app", nil, "launcher", "allow", nil, nil, "fake-admin"); err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{"navigation.openApp", "apps.listInstalled"} {
		t.Run(method+" granted", func(t *testing.T) {
			d, err := s.Authorize(ctx, "app", "device", "ios", []string{"launcher"}, method, 1)
			if err != nil || !d.Allowed {
				t.Fatalf("after grant: %+v %v", d, err)
			}
		})
	}
}

func TestPermissionRoutes(t *testing.T) {
	s, _, _ := testService(t)
	routes := Routes(s, nil)
	call := func(method, pattern, url, body string, path map[string]string) (*httptest.ResponseRecorder, error) {
		t.Helper()
		req := httptest.NewRequest(method, url, strings.NewReader(body))
		req = req.WithContext(httpx.WithActor(req.Context(), &httpx.Actor{Kind: httpx.ActorAdmin, ID: "fake-admin", Scopes: []string{"admin"}}))
		for k, v := range path {
			req.SetPathValue(k, v)
		}
		for _, route := range routes {
			if route.Method == method && route.Pattern == pattern {
				w := httptest.NewRecorder()
				return w, route.Handler(w, req)
			}
		}
		t.Fatalf("route missing: %s %s", method, pattern)
		return nil, nil
	}
	t.Run("sensitive confirmation", func(t *testing.T) {
		_, err := call("POST", "/admin/grants", "/admin/grants", `{"appId":"app","capability":"voice","decision":"allow"}`, nil)
		var p *httpx.Problem
		if !errors.As(err, &p) || p.Code != httpx.CodeInvalidArgument || !strings.Contains(p.Message, "confirmation") {
			t.Fatalf("error = %v", err)
		}
		w, err := call("POST", "/admin/grants", "/admin/grants", `{"appId":"app","capability":"voice","decision":"allow","confirm":true}`, nil)
		if err != nil || w.Code != http.StatusCreated {
			t.Fatalf("status=%d error=%v", w.Code, err)
		}
		var g Grant
		if err := json.Unmarshal(w.Body.Bytes(), &g); err != nil || g.ID == "" {
			t.Fatalf("grant=%+v error=%v", g, err)
		}
		w, err = call("POST", "/admin/grants/{id}/revoke", "/admin/grants/"+g.ID+"/revoke", "", map[string]string{"id": g.ID})
		if err != nil || w.Code != http.StatusOK {
			t.Fatalf("revoke status=%d error=%v", w.Code, err)
		}
		grants, err := s.List(context.Background(), "app")
		if err != nil || len(grants) != 1 || grants[0].RevokedAt == nil {
			t.Fatalf("grants=%+v error=%v", grants, err)
		}
	})
	t.Run("catalog target filter", func(t *testing.T) {
		// Current registry methods all support iOS; narrow one method to exercise
		// filtering even when the checked-in target sets happen to coincide.
		method := s.reg.byID["navigation.openApp"]
		method.Targets = []string{"android"}
		s.reg.byID[method.ID] = method
		w, err := call("GET", "/sdk/capabilities", "/sdk/capabilities?target=ios", "", nil)
		if err != nil {
			t.Fatal(err)
		}
		var got []struct {
			ID      string   `json:"id"`
			Targets []string `json:"targets"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if w.Code != http.StatusOK || len(got) != len(s.reg.All())-1 {
			t.Fatalf("status=%d filtered=%d all=%d", w.Code, len(got), len(s.reg.All()))
		}
		for _, m := range got {
			found := false
			for _, target := range m.Targets {
				if target == "ios" {
					found = true
				}
			}
			if !found {
				t.Errorf("%s lacks ios target", m.ID)
			}
		}
	})
}
