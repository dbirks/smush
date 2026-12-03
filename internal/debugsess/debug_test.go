package debugsess

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/testutil"
)

func TestDeviceIsolationAndExpiry(t *testing.T) {
	db := testutil.DB(t)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	s := &Service{db: db, now: func() time.Time { return now }}
	for _, q := range []string{`INSERT INTO apps(id,app_key,slug,display_name,status,created_at,updated_at) VALUES('app','app','app','App','active','x','x')`, `INSERT INTO devices(id,label,platform,jwk_thumbprint,public_jwk,runtime_version,status,created_at) VALUES('a','A','test','a','{}','1','active','x'),('b','B','test','b','{}','1','active','x')`, `INSERT INTO deployments(id,device_id,app_id,sequence,desired_generation,status,created_by,created_at,updated_at) VALUES('dep','a','app',1,1,'healthy','test','x','x')`} {
		if _, e := db.Exec(q); e != nil {
			t.Fatal(e)
		}
	}
	admin := &httpx.Actor{Kind: httpx.ActorAdmin, ID: "admin", Scopes: []string{"dev"}}
	device := func(id string) *httpx.Actor { return &httpx.Actor{Kind: httpx.ActorDevice, ID: id} }
	call := func(handler httpx.HandlerFunc, method, path, body string, actor *httpx.Actor, id, cmd string) (*httptest.ResponseRecorder, error) {
		r := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		r = r.WithContext(httpx.WithActor(r.Context(), actor))
		r.SetPathValue("id", id)
		r.SetPathValue("cmd", cmd)
		w := httptest.NewRecorder()
		return w, handler(w, r)
	}
	restricted := &httpx.Actor{Kind: httpx.ActorAdmin, AppIDs: []string{"other"}}
	_, err := call(s.create, "POST", "/", `{"appId":"app","deviceId":"a"}`, restricted, "", "")
	assertCode(t, err, httpx.CodeForbidden)
	w, err := call(s.create, "POST", "/", `{"appId":"app","deviceId":"a","ttlSeconds":60}`, admin, "", "")
	if err != nil {
		t.Fatal(err)
	}
	var session session
	if e := json.Unmarshal(w.Body.Bytes(), &session); e != nil {
		t.Fatal(e)
	}
	_, err = call(s.command, "POST", "/", `{"kind":"eval"}`, admin, session.ID, "")
	assertCode(t, err, httpx.CodeInvalidArgument)
	w, err = call(s.command, "POST", "/", `{"kind":"snapshot"}`, admin, session.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	var command struct {
		ID string `json:"id"`
	}
	if e := json.Unmarshal(w.Body.Bytes(), &command); e != nil {
		t.Fatal(e)
	}
	_, err = call(s.next, "GET", "/?wait=0", "", device("b"), "", "")
	assertCode(t, err, httpx.CodeNotFound)
	_, err = call(s.next, "GET", "/?wait=0", "", device("a"), "", "")
	if err != nil {
		t.Fatal(err)
	}
	_, err = call(s.result, "POST", "/", `{"commandId":"`+command.ID+`","ok":true,"result":{}}`, device("b"), session.ID, "")
	assertCode(t, err, httpx.CodeNotFound)
	_, err = call(s.result, "POST", "/", `{"commandId":"`+command.ID+`","ok":true,"result":{}}`, device("a"), session.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	_, err = call(s.close, "POST", "/", "", admin, session.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	_, err = call(s.command, "POST", "/", `{"kind":"logs"}`, admin, session.ID, "")
	assertCode(t, err, httpx.CodeNotFound)
	w, err = call(s.create, "POST", "/", `{"appId":"app","deviceId":"a","ttlSeconds":1}`, admin, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if e := json.Unmarshal(w.Body.Bytes(), &session); e != nil {
		t.Fatal(e)
	}
	now = now.Add(time.Second)
	_, err = call(s.command, "POST", "/", `{"kind":"logs"}`, admin, session.ID, "")
	assertCode(t, err, httpx.CodeNotFound)
}
func assertCode(t *testing.T, err error, code string) {
	t.Helper()
	var p *httpx.Problem
	if !errors.As(err, &p) || p.Code != code {
		t.Fatalf("got %v, want %s", err, code)
	}
}

func TestLongPollWakes(t *testing.T) {
	db := testutil.DB(t)
	now := time.Now().UTC()
	for _, q := range []string{`INSERT INTO apps(id,app_key,slug,display_name,status,created_at,updated_at) VALUES('app','app','app','App','active','x','x')`, `INSERT INTO devices(id,label,platform,jwk_thumbprint,public_jwk,runtime_version,status,created_at) VALUES('a','A','test','a','{}','1','active','x')`} {
		if _, e := db.Exec(q); e != nil {
			t.Fatal(e)
		}
	}
	_, err := db.Exec(`INSERT INTO debug_sessions(id,device_id,app_id,status,created_at,expires_at) VALUES('s','a','app','active',?,?)`, now.Format(time.RFC3339Nano), now.Add(time.Minute).Format(time.RFC3339Nano))
	if err != nil {
		t.Fatal(err)
	}
	s := &Service{db: db, now: time.Now}
	done := make(chan error, 1)
	go func() {
		r := httptest.NewRequest("GET", "/?wait=2", nil)
		r = r.WithContext(httpx.WithActor(r.Context(), &httpx.Actor{Kind: httpx.ActorDevice, ID: "a"}))
		done <- s.next(httptest.NewRecorder(), r)
	}()
	time.Sleep(150 * time.Millisecond)
	_, err = db.Exec(`INSERT INTO debug_commands(id,session_id,command,args_json,status,created_at,updated_at) VALUES('c','s','snapshot','{}','pending',?,?)`, now.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano))
	if err != nil {
		t.Fatal(err)
	}
	select {
	case err = <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("poll did not wake promptly")
	}
}
