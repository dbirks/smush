package permissions

import (
	"context"
	"errors"
	"github.com/dbirks/smush/internal/audit"
	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/testutil"
	"testing"
	"time"
)

type fakeAudit struct{ events []audit.Event }

func (a *fakeAudit) Record(_ context.Context, e audit.Event) error {
	a.events = append(a.events, e)
	return nil
}
func TestRegistryAndDecisions(t *testing.T) {
	r, err := LoadEmbedded()
	if err != nil {
		t.Fatal(err)
	}
	if len(r.All()) == 0 {
		t.Fatal("empty registry")
	}
	for _, tc := range []struct {
		id      string
		version int
		code    string
	}{{"missing.method", 1, httpx.CodeUnavailable}, {"navigation.openApp", 2, httpx.CodeIncompatible}} {
		_, err := r.Get(tc.id, tc.version)
		var p *httpx.Problem
		if !errors.As(err, &p) || p.Code != tc.code {
			t.Fatalf("%s: %v", tc.id, err)
		}
	}
	db := testutil.DB(t)
	a := &fakeAudit{}
	clock := testutil.NewClock()
	s := New(db, r, a, clock.Now)
	m, err := r.Get("navigation.openApp", 1)
	if err != nil {
		t.Fatal(err)
	}
	device := "device"
	other := "other"
	past := clock.Now().Add(-time.Second)
	rev := clock.Now()
	cases := []struct {
		name             string
		requested        []string
		gs               []Grant
		platform, reason string
		allowed          bool
	}{
		{"not requested", nil, nil, "ios", "not-requested", false}, {"no grant", []string{"launcher"}, nil, "ios", "no-grant", false}, {"allowed", []string{"navigation.openApp"}, []Grant{{Capability: "launcher", Decision: "allow"}}, "ios", "granted", true}, {"deny wins", []string{"launcher"}, []Grant{{Capability: "launcher", Decision: "allow"}, {Capability: "launcher", Decision: "deny", DeviceID: &device}}, "ios", "denied", false}, {"other device", []string{"launcher"}, []Grant{{Capability: "launcher", Decision: "allow", DeviceID: &other}}, "ios", "no-grant", false}, {"expired", []string{"launcher"}, []Grant{{Capability: "launcher", Decision: "allow", ExpiresAt: &past}}, "ios", "expired", false}, {"revoked", []string{"launcher"}, []Grant{{Capability: "launcher", Decision: "allow", RevokedAt: &rev}}, "ios", "no-grant", false}, {"unsupported", []string{"launcher"}, nil, "unsupported", "unsupported-target", false}}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := s.decide(m, device, tc.platform, tc.requested, tc.gs)
			if d.Allowed != tc.allowed || d.Reason != tc.reason {
				t.Fatalf("%+v", d)
			}
		})
	}
	for _, method := range []string{"navigation.openApp", "apps.listInstalled"} {
		d, err := s.Authorize(context.Background(), "app", device, "ios", []string{"launcher"}, method, 1)
		if err == nil || d.Reason != "no-grant" {
			t.Fatalf("%+v %v", d, err)
		}
	}
	if len(a.events) != 2 || a.events[0].Action != "capability.denied" || a.events[0].Outcome != audit.Denied {
		t.Fatal(a.events)
	}
	matrix, err := s.Matrix(context.Background(), "app", device, "ios", nil)
	if err != nil || len(matrix) != len(r.All()) {
		t.Fatalf("matrix: %d %v", len(matrix), err)
	}
}

func TestGrantLifecycle(t *testing.T) {
	ctx := context.Background()
	db := testutil.DB(t)
	clk := testutil.NewClock()
	reg, err := LoadEmbedded()
	if err != nil {
		t.Fatal(err)
	}
	s := New(db, reg, nil, clk.Now)
	_, err = db.Exec(`INSERT INTO apps (id,app_key,slug,display_name,status,created_at,updated_at) VALUES ('app','org.example.fake','fake','Fake','active','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`)
	if err != nil {
		t.Fatal(err)
	}
	g, err := s.Grant(ctx, "app", nil, "launcher", "allow", map[string]any{"maxRate": float64(2)}, nil, "test-admin")
	if err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{"navigation.openApp", "apps.listInstalled"} {
		d, err := s.Authorize(ctx, "app", "device", "ios", []string{"launcher"}, method, 1)
		if err != nil || !d.Allowed {
			t.Fatalf("%+v %v", d, err)
		}
	}
	sync, err := s.SyncGrants(ctx, "app", "device")
	if err != nil || len(sync) != 1 {
		t.Fatalf("sync: %v %v", sync, err)
	}
	if err = s.Revoke(ctx, g.ID); err != nil {
		t.Fatal(err)
	}
	d, err := s.Authorize(ctx, "app", "device", "ios", []string{"launcher"}, "navigation.openApp", 1)
	if err == nil || d.Reason != "no-grant" {
		t.Fatalf("%+v %v", d, err)
	}
}
