package preview

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/testutil"
)

func TestRelayRoundTripAndIsolation(t *testing.T) {
	db := testutil.DB(t)
	now := time.Now().UTC()
	s := New(db, func() time.Time { return now })
	if _, err := db.Exec(`INSERT INTO apps(id,app_key,slug,display_name,status,created_at,updated_at) VALUES('app','fake.app','fake','Fake','active','now','now')`); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"one", "two"} {
		if _, err := db.Exec(`INSERT INTO preview_sessions(id,app_id,generation,profile,status,created_at,expires_at) VALUES(?,'app',1,'watch','active',?,?)`, id, now.Format(time.RFC3339Nano), now.Add(time.Hour).Format(time.RFC3339Nano)); err != nil {
			t.Fatal(err)
		}
	}
	actor := &httpx.Actor{Kind: httpx.ActorAdmin, Scopes: []string{"dev"}, Session: true}
	req := func(method, id, body string) *http.Request {
		r := httptest.NewRequest(method, "http://example.test/", bytes.NewBufferString(body))
		r.SetPathValue("id", id)
		return r.WithContext(httpx.WithActor(r.Context(), actor))
	}
	done := make(chan error, 1)
	rec := httptest.NewRecorder()
	go func() { done <- s.command(rec, req("POST", "one", `{"command":"snapshot","args":{"timeoutMs":2000}}`)) }()
	var command struct {
		ID string `json:"id"`
	}
	deadline := time.Now().Add(time.Second)
	for command.ID == "" && time.Now().Before(deadline) {
		r := httptest.NewRecorder()
		if e := s.next(r, req("GET", "one", "")); e != nil {
			t.Fatal(e)
		}
		if r.Code == 200 {
			if e := json.Unmarshal(r.Body.Bytes(), &command); e != nil {
				t.Fatal(e)
			}
		}
	}
	if command.ID == "" {
		t.Fatal("command was not delivered")
	}
	other := httptest.NewRecorder()
	err := s.result(other, req("POST", "two", `{"commandId":"`+command.ID+`","ok":true,"result":{}}`))
	if p, ok := err.(*httpx.Problem); !ok || p.Code != httpx.CodeNotFound {
		t.Fatalf("cross-session result: %v", err)
	}
	err = s.result(httptest.NewRecorder(), req("POST", "one", `{"commandId":"`+command.ID+`","ok":true,"result":{"value":1}}`))
	if err != nil {
		t.Fatal(err)
	}
	if err = <-done; err != nil {
		t.Fatal(err)
	}
	if rec.Code != 200 {
		t.Fatalf("response %d: %s", rec.Code, rec.Body.String())
	}
	if _, err = s.session(context.Background(), "one", ""); err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Hour)
	if _, err = s.session(context.Background(), "one", ""); err == nil {
		t.Fatal("expired session accepted")
	}
}
