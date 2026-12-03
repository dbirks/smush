package appconfig

import (
	"context"
	"encoding/json"
	"github.com/dbirks/smush/internal/testutil"
	"testing"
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
