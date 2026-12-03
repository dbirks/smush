package preview

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/auth"
	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/testutil"
)

func TestDriverTokenSingleUseAndLoopback(t *testing.T) {
	db := testutil.DB(t)
	now := time.Now().UTC()
	a := auth.New(db, func() time.Time { return now })
	bootstrap, _, err := a.Bootstrap(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = a.RedeemBootstrap(t.Context(), bootstrap, "test"); err != nil {
		t.Fatal(err)
	}
	var admin string
	if err = db.QueryRow(`SELECT id FROM administrators LIMIT 1`).Scan(&admin); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`INSERT INTO apps(id,app_key,slug,display_name,status,created_at,updated_at) VALUES('app','fake.app','fake','Fake','active','now','now')`); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`INSERT INTO preview_sessions(id,app_id,generation,profile,status,created_at,expires_at) VALUES('s','app',1,'watch','active',?,?)`, now.Format(time.RFC3339Nano), now.Add(time.Hour).Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	s := New(db, func() time.Time { return now })
	s.SetAuth(a)
	req := httptest.NewRequest(http.MethodPost, "http://localhost/", nil)
	req.SetPathValue("id", "s")
	req = req.WithContext(httpx.WithActor(req.Context(), &httpx.Actor{Kind: httpx.ActorAdmin, ID: admin, Scopes: []string{"dev"}}))
	rec := httptest.NewRecorder()
	if err = s.issueDriverToken(rec, req); err != nil {
		t.Fatal(err)
	}
	var issued struct {
		Token string `json:"token"`
	}
	if err = json.Unmarshal(rec.Body.Bytes(), &issued); err != nil {
		t.Fatal(err)
	}
	redeem := func(addr string) error {
		body, _ := json.Marshal(map[string]string{"token": issued.Token})
		r := httptest.NewRequest(http.MethodPost, "http://localhost/", bytes.NewReader(body))
		r.RemoteAddr = addr
		return s.redeemDriverToken(httptest.NewRecorder(), r)
	}
	if err = redeem("192.0.2.1:1234"); err == nil {
		t.Fatal("remote redemption accepted")
	}
	if err = redeem("127.0.0.1:1234"); err != nil {
		t.Fatal(err)
	}
	if err = redeem("127.0.0.1:1234"); err == nil {
		t.Fatal("token reused")
	}
}
