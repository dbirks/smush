package preview

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/testutil"
)

type fakeBundle struct{ calls int }

func (f *fakeBundle) Bundle(_ context.Context, app string, generation int) (string, json.RawMessage, error) {
	f.calls++
	return "bundle", json.RawMessage(`{"name":"fake"}`), nil
}
func TestBundleAuthorization(t *testing.T) {
	db := testutil.DB(t)
	now := time.Now().UTC()
	if _, err := db.Exec(`INSERT INTO apps(id,app_key,slug,display_name,status,created_at,updated_at) VALUES('app','fake.app','fake','Fake','active','now','now')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO preview_sessions(id,app_id,generation,profile,status,created_at,expires_at) VALUES('s','app',1,'watch','active',?,?)`, now.Format(time.RFC3339Nano), now.Add(time.Hour).Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	s := New(db, func() time.Time { return now })
	f := &fakeBundle{}
	s.SetBundleSource(f)
	request := func(app string) error {
		r := httptest.NewRequest("GET", "http://localhost/", nil)
		r.SetPathValue("id", "s")
		r = r.WithContext(httpx.WithActor(r.Context(), &httpx.Actor{Kind: httpx.ActorAdmin, Scopes: []string{"dev"}, AppIDs: []string{app}}))
		return s.bundle(httptest.NewRecorder(), r)
	}
	if err := request("other"); err == nil || f.calls != 0 {
		t.Fatalf("unauthorized request: %v, calls %d", err, f.calls)
	}
	if err := request("app"); err != nil || f.calls != 1 {
		t.Fatalf("authorized request: %v, calls %d", err, f.calls)
	}
}
