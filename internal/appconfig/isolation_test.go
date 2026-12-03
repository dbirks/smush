package appconfig

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/dbirks/smush/internal/testutil"
)

func TestDevicePrecedenceAndAppIsolation(t *testing.T) {
	db := testutil.DB(t)
	for _, id := range []string{"a", "b"} {
		if _, err := db.Exec(`INSERT INTO apps(id,app_key,slug,display_name,status,created_at,updated_at) VALUES(?,?,?,?, 'active','now','now')`, id, id, id, id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`INSERT INTO devices(id,label,platform,jwk_thumbprint,public_jwk,runtime_version,status,created_at) VALUES('dev','test','test','fake-thumbprint','{}','1','active','now')`); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	s := New(db, nil)
	schema := json.RawMessage(`{"type":"object","properties":{"defaultOnly":{"type":"string","default":"default"},"appOnly":{"type":"string","default":"default"},"override":{"type":"string","default":"default"},"nested":{"type":"object","properties":{"app":{"type":"string","default":"default"},"device":{"type":"string","default":"default"}}}}}`)
	device := "dev"
	if _, _, err := s.Set(ctx, "a", nil, schema, map[string]any{"appOnly": "app", "override": "app", "nested": map[string]any{"app": "app"}}, "tester", false); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Set(ctx, "a", &device, schema, map[string]any{"override": "device", "nested": map[string]any{"device": "device"}}, "tester", false); err != nil {
		t.Fatal(err)
	}
	values, _, version, err := s.Effective(ctx, "a", &device, schema)
	want := map[string]any{"defaultOnly": "default", "appOnly": "app", "override": "device", "nested": map[string]any{"app": "app", "device": "device"}}
	if err != nil || version != 2 || !reflect.DeepEqual(values, want) {
		t.Fatalf("effective: %v version %d error %v", values, version, err)
	}
	values, _, version, err = s.Effective(ctx, "b", &device, schema)
	want = map[string]any{"defaultOnly": "default", "appOnly": "default", "override": "default", "nested": map[string]any{"app": "default", "device": "default"}}
	if err != nil || version != 0 || !reflect.DeepEqual(values, want) {
		t.Fatalf("other app: %v version %d error %v", values, version, err)
	}
	for _, d := range []*string{nil, &device} {
		history, err := s.History(ctx, "b", d)
		if err != nil || len(history) != 0 {
			t.Fatalf("other app history: %v %v", history, err)
		}
		if _, err := s.Rollback(ctx, "b", d, 1, schema, "tester"); err == nil {
			t.Fatal("other app rollback exposed version")
		}
	}
}
