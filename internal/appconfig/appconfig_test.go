package appconfig

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/dbirks/smush/internal/audit"
	"github.com/dbirks/smush/internal/testutil"
)

func TestConfigVersions(t *testing.T) {
	db := testutil.DB(t)
	_, e := db.Exec(`INSERT INTO apps(id,app_key,slug,display_name,status,created_at,updated_at) VALUES('app','test.app','test','Test','active','now','now')`)
	if e != nil {
		t.Fatal(e)
	}
	ctx := context.Background()
	s := New(db, nil)
	schema := json.RawMessage(`{"type":"object","properties":{"name":{"type":"string","default":"default"},"secret":{"type":"string","x-smush-secret":"vault"}},"required":["name"]}`)
	if e := ValidateSchema(schema); e != nil {
		t.Fatal(e)
	}
	if ValidateSchema(json.RawMessage(`{"type":"object","$ref":"x"}`)) == nil {
		t.Fatal("accepted unsupported keyword")
	}
	n, _, e := s.Set(ctx, "app", nil, schema, map[string]any{"name": "first", "secret": "credential"}, "tester", true)
	if e != nil || n != 1 {
		t.Fatal(n, e)
	}
	h, e := s.History(ctx, "app", nil)
	if e != nil || len(h) != 0 {
		t.Fatal(h, e)
	}
	n, _, e = s.Set(ctx, "app", nil, schema, map[string]any{"name": "first", "secret": "credential"}, "tester", false)
	if e != nil || n != 1 {
		t.Fatal(n, e)
	}
	v, a, _, e := s.Effective(ctx, "app", nil, schema)
	if e != nil || v["name"] != "first" || a["secret"] != "credential" || v["secret"] != nil {
		t.Fatal(v, a, e)
	}
	_, _, e = s.Set(ctx, "app", nil, schema, map[string]any{"secret": "Not an alias!"}, "tester", false)
	if e == nil {
		t.Fatal("accepted invalid alias")
	}
	_, _, e = s.Set(ctx, "app", nil, schema, map[string]any{"name": "second"}, "tester", false)
	if e != nil {
		t.Fatal(e)
	}
	n, e = s.Rollback(ctx, "app", nil, 1, schema, "tester")
	if e != nil || n != 3 {
		t.Fatal(n, e)
	}
	h, e = s.History(ctx, "app", nil)
	if e != nil || len(h) != 3 {
		t.Fatal(h, e)
	}
}

func TestConfigAuditSetAndRollback(t *testing.T) {
	db := testutil.DB(t)
	if _, err := db.Exec(`INSERT INTO apps(id,app_key,slug,display_name,status,created_at,updated_at) VALUES('app','test.app','test','Test','active','now','now')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO devices(id,label,platform,jwk_thumbprint,public_jwk,runtime_version,status,created_at) VALUES('dev-1','watch','watchos','fake-thumbprint','{}','1','active','now')`); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	clk := testutil.NewClock()
	s := New(db, clk.Now)
	aud := audit.New(db, clk.Now)
	schema := json.RawMessage(`{
		"type":"object",
		"properties":{
			"name":{"type":"string","default":"default"},
			"endpoint":{"type":"string"},
			"secret":{"type":"string","x-smush-secret":"vault"},
			"nested":{"type":"object","properties":{"host":{"type":"string"},"port":{"type":"integer"}}}
		},
		"required":["name"]
	}`)

	sensitiveLooking := "Bearer fake-sensitive-looking-nonsecret"
	secretAlias := "vault-secret-alias"

	// Dry run must not emit an audit event.
	if _, _, err := s.Set(ctx, "app", nil, schema, map[string]any{"name": "dry", "endpoint": sensitiveLooking}, "adm-dry", true); err != nil {
		t.Fatal(err)
	}
	events, _, err := aud.List(ctx, audit.Query{Target: "app"})
	if err != nil || len(events) != 0 {
		t.Fatalf("dry run emitted audit events: %+v, err=%v", events, err)
	}

	// App-level Set.
	v1, _, err := s.Set(ctx, "app", nil, schema, map[string]any{
		"name":     "first-name",
		"endpoint": sensitiveLooking,
		"secret":   secretAlias,
		"nested":   map[string]any{"host": "a.example", "port": 8080},
	}, "adm-1", false)
	if err != nil || v1 != 1 {
		t.Fatalf("v1=%d err=%v", v1, err)
	}

	// Device-level Set.
	dev := "dev-1"
	v2, _, err := s.Set(ctx, "app", &dev, schema, map[string]any{
		"name": "device-name",
	}, "adm-2", false)
	if err != nil || v2 != 2 {
		t.Fatalf("v2=%d err=%v", v2, err)
	}

	// Second app-level Set changing nested.host only.
	v3, _, err := s.Set(ctx, "app", nil, schema, map[string]any{
		"name":     "first-name",
		"endpoint": sensitiveLooking,
		"secret":   secretAlias,
		"nested":   map[string]any{"host": "b.example", "port": 8080},
	}, "adm-3", false)
	if err != nil || v3 != 3 {
		t.Fatalf("v3=%d err=%v", v3, err)
	}

	// Rollback app-level to v1 -> creates v4 and writes one appconfig.rollback audit event.
	v4, err := s.Rollback(ctx, "app", nil, 1, schema, "adm-4")
	if err != nil || v4 != 4 {
		t.Fatalf("v4=%d err=%v", v4, err)
	}

	// Device-level Set then Rollback to v2 -> creates v6.
	v5, _, err := s.Set(ctx, "app", &dev, schema, map[string]any{
		"name": "device-name-2",
	}, "adm-5", false)
	if err != nil || v5 != 5 {
		t.Fatalf("v5=%d err=%v", v5, err)
	}
	v6, err := s.Rollback(ctx, "app", &dev, v2, schema, "adm-6")
	if err != nil || v6 != 6 {
		t.Fatalf("v6=%d err=%v", v6, err)
	}

	events, _, err = aud.List(ctx, audit.Query{Target: "app"})
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 6 {
		t.Fatalf("got %d audit events, want 6: %+v", len(events), events)
	}

	// Ensure no config values ever appear in audit_events.context.
	rows, err := db.Query(`SELECT context FROM audit_events WHERE target = 'app'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			t.Fatal(err)
		}
		for _, forbidden := range []string{sensitiveLooking, secretAlias, "first-name", "device-name", "a.example", "b.example", "8080"} {
			if strings.Contains(raw, forbidden) {
				t.Fatalf("audit context leaked value %q: %s", forbidden, raw)
			}
		}
	}

	// Check event 0: app-level Set v0 -> v1.
	ev0 := events[0]
	if ev0.Action != "appconfig.set" || ev0.ActorKind != "admin" || ev0.ActorID != "adm-1" || ev0.Target != "app" || ev0.Outcome != audit.OK {
		t.Fatalf("ev0 header = %+v", ev0)
	}
	if ev0.Context["deviceId"] != nil || ev0.Context["fromVersion"] != json.Number("0") || ev0.Context["toVersion"] != json.Number("1") {
		t.Fatalf("ev0 versions/device = %+v", ev0.Context)
	}
	if !reflect.DeepEqual(ev0.Context["changedPaths"], []any{"endpoint", "name", "nested.host", "nested.port", "secret"}) {
		t.Fatalf("ev0 changedPaths = %#v", ev0.Context["changedPaths"])
	}

	// Check event 1: device-level Set v0 -> v2.
	ev1 := events[1]
	if ev1.Action != "appconfig.set" || ev1.ActorID != "adm-2" || ev1.Context["deviceId"] != "dev-1" || ev1.Context["fromVersion"] != json.Number("0") || ev1.Context["toVersion"] != json.Number("2") {
		t.Fatalf("ev1 = %+v", ev1)
	}
	if !reflect.DeepEqual(ev1.Context["changedPaths"], []any{"name"}) {
		t.Fatalf("ev1 changedPaths = %#v", ev1.Context["changedPaths"])
	}

	// Check event 2: app-level Set v1 -> v3.
	ev2 := events[2]
	if ev2.Action != "appconfig.set" || ev2.ActorID != "adm-3" || ev2.Context["deviceId"] != nil || ev2.Context["fromVersion"] != json.Number("1") || ev2.Context["toVersion"] != json.Number("3") {
		t.Fatalf("ev2 = %+v", ev2)
	}
	if !reflect.DeepEqual(ev2.Context["changedPaths"], []any{"nested.host"}) {
		t.Fatalf("ev2 changedPaths = %#v", ev2.Context["changedPaths"])
	}

	// Check event 3: app-level Rollback v3 -> v4 (targetVersion 1).
	ev3 := events[3]
	if ev3.Action != "appconfig.rollback" || ev3.ActorKind != "admin" || ev3.ActorID != "adm-4" || ev3.Target != "app" {
		t.Fatalf("ev3 header = %+v", ev3)
	}
	if ev3.Context["deviceId"] != nil || ev3.Context["fromVersion"] != json.Number("3") || ev3.Context["toVersion"] != json.Number("4") || ev3.Context["targetVersion"] != json.Number("1") {
		t.Fatalf("ev3 versions/device = %+v", ev3.Context)
	}
	if !reflect.DeepEqual(ev3.Context["changedPaths"], []any{"nested.host"}) {
		t.Fatalf("ev3 changedPaths = %#v", ev3.Context["changedPaths"])
	}

	// Check event 5: device-level Rollback v5 -> v6 (targetVersion 2).
	ev5 := events[5]
	if ev5.Action != "appconfig.rollback" || ev5.ActorID != "adm-6" || ev5.Context["deviceId"] != "dev-1" || ev5.Context["fromVersion"] != json.Number("5") || ev5.Context["toVersion"] != json.Number("6") || ev5.Context["targetVersion"] != json.Number("2") {
		t.Fatalf("ev5 = %+v", ev5)
	}
	if !reflect.DeepEqual(ev5.Context["changedPaths"], []any{"name"}) {
		t.Fatalf("ev5 changedPaths = %#v", ev5.Context["changedPaths"])
	}
}
