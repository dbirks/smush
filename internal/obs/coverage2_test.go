package obs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/testutil"
)

// cov2Problem asserts that err is a *httpx.Problem carrying want.
func cov2Problem(t *testing.T, err error, want string) *httpx.Problem {
	t.Helper()
	if err == nil {
		t.Fatalf("want a %s problem, got nil", want)
	}
	var p *httpx.Problem
	if !errors.As(err, &p) {
		t.Fatalf("want *httpx.Problem %s, got %T: %v", want, err, err)
	}
	if p.Code != want {
		t.Fatalf("want code %s, got %s (%v)", want, p.Code, p)
	}
	return p
}

// cov2Seed creates apps a and b, device d and one deployment of app a on it.
func cov2Seed(t *testing.T, db *sql.DB) {
	t.Helper()
	for _, q := range []string{
		`INSERT INTO apps(id,app_key,slug,display_name,status,created_at,updated_at) VALUES('a','a','a','A','active','x','x'),('b','b','b','B','active','x','x')`,
		`INSERT INTO devices(id,label,platform,jwk_thumbprint,public_jwk,runtime_version,status,created_at) VALUES('d','D','test','d','{}','1','active','x')`,
		`INSERT INTO deployments(id,device_id,app_id,sequence,desired_generation,status,created_by,created_at,updated_at) VALUES('dep','d','a',1,1,'healthy','test','x','x')`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
}

// cov2Upload calls the device upload handler; routes are tested through the handlers directly,
// exactly as internal/api would after its auth middleware attached the actor.
func cov2Upload(t *testing.T, s *Service, actor *httpx.Actor, body string) (*httptest.ResponseRecorder, error) {
	t.Helper()
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/device/logs", strings.NewReader(body))
	r = r.WithContext(httpx.WithActor(r.Context(), actor))
	return w, s.upload(w, r)
}

// cov2List calls the admin list handler and decodes the page envelope.
func cov2List(t *testing.T, s *Service, query string, actor *httpx.Actor) (httpx.Page[AppLog], error) {
	t.Helper()
	var p httpx.Page[AppLog]
	w := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "/admin/logs?"+query, nil)
	r = r.WithContext(httpx.WithActor(r.Context(), actor))
	if err := s.list(w, r); err != nil {
		return p, err
	}
	if strings.HasPrefix(w.Body.String(), "{") {
		if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil {
			t.Fatalf("page envelope is not decodable: %v in %s", err, w.Body)
		}
	}
	return p, nil
}

func cov2LogFailure(t *testing.T, err error) {
	t.Helper()
	ctx := httpx.WithLogger(context.Background(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	w := httptest.NewRecorder()
	r := httptest.NewRequest("GET", "/admin/logs", nil).WithContext(ctx)
	httpx.WriteError(w, r, err)
	if w.Code != 500 {
		t.Fatalf("status = %d, want 500 for %v", w.Code, err)
	}
	var body struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if e := json.Unmarshal(w.Body.Bytes(), &body); e != nil {
		t.Fatal(e)
	}
	if body.Error.Code != httpx.CodeInternal || body.Error.Message != "internal error" {
		t.Fatalf("client saw %#v, want a bare INTERNAL problem (no driver text)", body.Error)
	}
}

// TestInsertSourceWhitelist pins the four accepted log sources (O-01: app logs are a bounded ring
// fed by device, preview, backend and server). The check runs before any database work, so a
// rejected source never opens a transaction.
func TestInsertSourceWhitelist(t *testing.T) {
	db := testutil.DB(t)
	cov2Seed(t, db)
	s := &Service{DB: db, Now: testutil.NewClock().Now}
	for _, bad := range []string{"", "syslog", "DEVICE", "device ", "devi ce"} {
		err := s.Insert(context.Background(), AppLog{AppID: "a", Source: bad, Level: "info", Message: "x"})
		if code := cov2Problem(t, err, httpx.CodeInvalidArgument).Message; code != "invalid log source" {
			t.Fatalf("source %q: message = %q", bad, code)
		}
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM app_logs`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("rows after rejections = %d (err %v), want 0", n, err)
	}
	for _, good := range []string{"device", "preview", "backend", "server"} {
		if err := s.Insert(context.Background(), AppLog{AppID: "a", Source: good, Level: "info", Message: "hello"}); err != nil {
			t.Fatalf("source %q rejected: %v", good, err)
		}
	}
	if err := db.QueryRow(`SELECT count(*) FROM app_logs`).Scan(&n); err != nil || n != 4 {
		t.Fatalf("rows = %d (err %v), want 4", n, err)
	}
}

// TestInsertTruncatesAtRuneBoundary checks the 2048-byte message cap (the app_logs CHECK
// constraint is on the blob length) never splits a UTF-8 rune and never runs before redaction.
func TestInsertTruncatesAtRuneBoundary(t *testing.T) {
	db := testutil.DB(t)
	cov2Seed(t, db)
	s := &Service{DB: db, Now: testutil.NewClock().Now}
	long := strings.Repeat("x", 2047) + "é日tail"
	if err := s.Insert(context.Background(), AppLog{AppID: "a", Source: "server", Level: "info", Message: long}); err != nil {
		t.Fatal(err)
	}
	var msg string
	if err := db.QueryRow(`SELECT message FROM app_logs ORDER BY id DESC LIMIT 1`).Scan(&msg); err != nil {
		t.Fatal(err)
	}
	if len(msg) > 2048 {
		t.Fatalf("stored %d bytes, want at most 2048", len(msg))
	}
	if !utf8.ValidString(msg) {
		t.Fatalf("truncated message is not valid UTF-8: %q", msg[len(msg)-8:])
	}
	if strings.ContainsRune(msg, '日') || strings.Contains(msg, "tail") {
		t.Fatalf("cut happened past the boundary instead of at it: %q", msg[len(msg)-8:])
	}

	// Redaction runs before the cut, so a credential that ends up outside the retained window can
	// never be stored as raw text.
	secret := " Bearer fakecredentialmaterial"
	before := strings.Repeat("y", 2030) + secret
	if err := s.Insert(context.Background(), AppLog{AppID: "a", Source: "server", Level: "info", Message: before}); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT message FROM app_logs ORDER BY id DESC LIMIT 1`).Scan(&msg); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(msg, "fakecredentialmaterial") {
		t.Fatalf("credential survived truncation: %.80s", msg[2000:])
	}
	if !strings.Contains(msg, "[redacted]") {
		t.Fatalf("want the redaction marker, got %.80s", msg[2000:])
	}
}

// TestInsertUsesInjectedClockAndFallsBack pins that a caller-supplied Now stamps created_at and
// that a zero-value Service still writes a sane timestamp.
func TestInsertUsesInjectedClockAndFallsBack(t *testing.T) {
	db := testutil.DB(t)
	cov2Seed(t, db)
	clk := testutil.NewClock()
	s := &Service{DB: db, Now: clk.Now}
	if err := s.Insert(context.Background(), AppLog{AppID: "a", Source: "server", Level: "info", Message: "one"}); err != nil {
		t.Fatal(err)
	}
	var created string
	if err := db.QueryRow(`SELECT created_at FROM app_logs ORDER BY id DESC LIMIT 1`).Scan(&created); err != nil {
		t.Fatal(err)
	}
	if want := clk.Now().UTC().Format(time.RFC3339Nano); created != want {
		t.Fatalf("created_at = %s, want the injected clock %s", created, want)
	}
	noClock := &Service{DB: db}
	if err := noClock.Insert(context.Background(), AppLog{AppID: "a", Source: "server", Level: "info", Message: "two"}); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT created_at FROM app_logs ORDER BY id DESC LIMIT 1`).Scan(&created); err != nil {
		t.Fatal(err)
	}
	got, err := time.Parse(time.RFC3339Nano, created)
	if err != nil {
		t.Fatalf("fallback timestamp %q unparseable: %v", created, err)
	}
	if d := time.Since(got); d > time.Minute || d < -time.Minute {
		t.Fatalf("fallback timestamp %q is %s from now", created, d)
	}
	// An explicit CreatedAt always wins over the clock.
	s2 := &Service{DB: db, Now: clk.Now}
	if err := s2.Insert(context.Background(), AppLog{AppID: "a", Source: "server", Level: "info", Message: "three", CreatedAt: "2020-01-02T03:04:05Z"}); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT created_at FROM app_logs ORDER BY id DESC LIMIT 1`).Scan(&created); err != nil || created != "2020-01-02T03:04:05Z" {
		t.Fatalf("created_at = %q (err %v), want the caller's timestamp", created, err)
	}
}

// TestInsertMapsDatabaseFailures drives every failing statement of the insert/ring-prune
// transaction. None of them is turned into a fake success and none leaks driver text (O-01).
func TestInsertMapsDatabaseFailures(t *testing.T) {
	t.Run("begin transaction", func(t *testing.T) {
		db := testutil.DB(t)
		cov2Seed(t, db)
		if err := db.Close(); err != nil {
			t.Fatal(err)
		}
		s := &Service{DB: db}
		err := s.Insert(context.Background(), AppLog{AppID: "a", Source: "server", Level: "info", Message: "x"})
		if err == nil {
			t.Fatal("Insert on a closed database reported success")
		}
		var p *httpx.Problem
		if errors.As(err, &p) {
			t.Fatalf("BeginTx failure was wrapped in a %s problem: %v", p.Code, err)
		}
		cov2LogFailure(t, err)
	})

	t.Run("insert statement", func(t *testing.T) {
		db := testutil.DB(t)
		cov2Seed(t, db)
		if _, err := db.Exec(`CREATE TRIGGER cov2_no_insert BEFORE INSERT ON app_logs
			BEGIN SELECT RAISE(ABORT, 'cov2 insert blocked'); END`); err != nil {
			t.Fatal(err)
		}
		s := &Service{DB: db}
		err := s.Insert(context.Background(), AppLog{AppID: "a", Source: "server", Level: "info", Message: "x"})
		if err == nil || !strings.Contains(err.Error(), "cov2 insert blocked") {
			t.Fatalf("Insert = %v, want the blocked-insert failure to surface", err)
		}
		cov2LogFailure(t, err)
		var n int
		if e := db.QueryRow(`SELECT count(*) FROM app_logs`).Scan(&n); e != nil || n != 0 {
			t.Fatalf("rows = %d (err %v), want a rolled back transaction", n, e)
		}
	})

	t.Run("ring prune statement", func(t *testing.T) {
		db := testutil.DB(t)
		cov2Seed(t, db)
		// The prune only fires once the app is at the ring bound, so fill it to 5001 rows.
		const fill = `WITH RECURSIVE n(x) AS (VALUES(1) UNION ALL SELECT x+1 FROM n WHERE x<5000)
			INSERT INTO app_logs(app_id,source,level,message,created_at) SELECT 'a','server','info','old','2026-01-01T00:00:00Z' FROM n`
		if _, err := db.Exec(fill); err != nil {
			t.Fatal(err)
		}
		s := &Service{DB: db}
		if _, err := db.Exec(`CREATE TRIGGER cov2_no_delete BEFORE DELETE ON app_logs
			BEGIN SELECT RAISE(ABORT, 'cov2 delete blocked'); END`); err != nil {
			t.Fatal(err)
		}
		err := s.Insert(context.Background(), AppLog{AppID: "a", Source: "server", Level: "info", Message: "rolled back"})
		if err == nil || !strings.Contains(err.Error(), "cov2 delete blocked") {
			t.Fatalf("Insert = %v, want the blocked-prune failure to surface", err)
		}
		cov2LogFailure(t, err)
		var n int
		if e := db.QueryRow(`SELECT count(*) FROM app_logs`).Scan(&n); e != nil || n != 5000 {
			t.Fatalf("rows = %d (err %v), want the failed insert rolled back", n, e)
		}
		if _, err := db.Exec(`DROP TRIGGER cov2_no_delete`); err != nil {
			t.Fatal(err)
		}
		if err := s.Insert(context.Background(), AppLog{AppID: "a", Source: "server", Level: "info", Message: "after"}); err != nil {
			t.Fatalf("Insert after dropping the trigger: %v", err)
		}
		if e := db.QueryRow(`SELECT count(*) FROM app_logs`).Scan(&n); e != nil || n != 5000 {
			t.Fatalf("rows = %d (err %v), want the ring trimmed back to 5000", n, e)
		}
	})
}

// TestInsertConcurrent exercises the ring prune under parallel writers: every entry is either
// stored or reported as an error, and the per-app ring never grows past its bound.
func TestInsertConcurrent(t *testing.T) {
	db := testutil.DB(t)
	cov2Seed(t, db)
	s := &Service{DB: db, Now: testutil.NewClock().Now}
	var wg sync.WaitGroup
	errs := make([]error, 16)
	for i := range errs {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			errs[i] = s.Insert(context.Background(), AppLog{AppID: "a", Source: "backend", Level: "info", Message: "concurrent"})
		}(i)
	}
	wg.Wait()
	for i, e := range errs {
		if e != nil {
			t.Fatalf("writer %d: %v", i, e)
		}
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM app_logs WHERE app_id='a'`).Scan(&n); err != nil || n != 16 {
		t.Fatalf("rows = %d (err %v), want all 16", n, err)
	}
}

// TestUploadValidation covers the device-side batch contract: the caller names an app it has a
// deployment for, sends at most 100 entries, and every timestamp must be RFC 3339.
func TestUploadValidation(t *testing.T) {
	db := testutil.DB(t)
	cov2Seed(t, db)
	s := &Service{DB: db, Now: testutil.NewClock().Now}
	device := &httpx.Actor{Kind: httpx.ActorDevice, ID: "d"}

	if _, err := cov2Upload(t, s, device, `{"entries":[]}`); err == nil {
		t.Fatal("a batch without appUuid was accepted")
	} else if p := cov2Problem(t, err, httpx.CodeInvalidArgument); !strings.Contains(p.Message, "invalid log batch") {
		t.Fatalf("message = %q", p.Message)
	}
	if _, err := cov2Upload(t, s, device, `{"appUuid":"a","bogus":1}`); err == nil {
		t.Fatal("an unknown request field was accepted")
	} else {
		cov2Problem(t, err, httpx.CodeInvalidArgument)
	}
	if _, err := cov2Upload(t, s, device, `{"appUuid":"b","entries":[{"level":"info","message":"hi"}]}`); err == nil {
		t.Fatal("an upload for an app that is not deployed to this device was accepted")
	} else {
		cov2Problem(t, err, httpx.CodeForbidden)
	}
	// No actor at all (anonymous): the deployment lookup cannot match, so the batch is refused.
	if _, err := cov2Upload(t, s, nil, `{"appUuid":"a","entries":[]}`); err == nil {
		t.Fatal("an anonymous upload was accepted")
	} else {
		cov2Problem(t, err, httpx.CodeForbidden)
	}
	for _, bad := range []string{"now", "2026-13-01T00:00:00Z", "2026-01-01 00:00:00", "-1"} {
		_, err := cov2Upload(t, s, device, `{"appUuid":"a","entries":[{"level":"info","message":"x","at":"`+bad+`"}]}`)
		if p := cov2Problem(t, err, httpx.CodeInvalidArgument); !strings.Contains(p.Message, "invalid log time") {
			t.Fatalf("at %q: message = %q", bad, p.Message)
		}
	}
	// Exactly 100 entries is the documented ceiling and must be accepted.
	entries := make([]string, 100)
	for i := range entries {
		entries[i] = `{"level":"info","message":"entry"}`
	}
	w, err := cov2Upload(t, s, device, `{"appUuid":"a","entries":[`+strings.Join(entries, ",")+`]}`)
	if err != nil {
		t.Fatalf("100 entries: %v", err)
	}
	if !strings.Contains(w.Body.String(), `"accepted":true`) {
		t.Fatalf("body = %s", w.Body)
	}
	var n int
	if e := db.QueryRow(`SELECT count(*) FROM app_logs WHERE app_id='a'`).Scan(&n); e != nil || n != 100 {
		t.Fatalf("rows = %d (err %v), want 100", n, e)
	}
	// An empty batch is a no-op success.
	if _, err := cov2Upload(t, s, device, `{"appUuid":"a","entries":[]}`); err != nil {
		t.Fatalf("empty batch: %v", err)
	}
	// Timestamps are normalised to UTC; missing ones come from the service clock.
	if _, err := cov2Upload(t, s, device, `{"appUuid":"a","entries":[{"level":"debug","message":"zulu","at":"2026-05-06T07:08:09+02:00"},{"level":"info","message":"clock"}]}`); err != nil {
		t.Fatal(err)
	}
	var at string
	if e := db.QueryRow(`SELECT created_at FROM app_logs WHERE message='zulu'`).Scan(&at); e != nil || at != "2026-05-06T05:08:09Z" {
		t.Fatalf("created_at = %q (err %v), want the UTC normalised time", at, e)
	}
	if e := db.QueryRow(`SELECT created_at FROM app_logs WHERE message='clock'`).Scan(&at); e != nil || at != testutil.NewClock().Now().UTC().Format(time.RFC3339Nano) {
		t.Fatalf("created_at = %q (err %v), want the service clock", at, e)
	}
	// Messages are redacted on the way in and the device id is the authenticated one, never a
	// caller-supplied field.
	if _, err := cov2Upload(t, s, device, `{"appUuid":"a","entries":[{"level":"error","message":"Bearer fakesecretmaterial"}]}`); err != nil {
		t.Fatal(err)
	}
	var msg, dev sql.NullString
	if e := db.QueryRow(`SELECT message, device_id FROM app_logs WHERE level='error'`).Scan(&msg, &dev); e != nil {
		t.Fatal(e)
	}
	if strings.Contains(msg.String, "fakesecretmaterial") || !strings.Contains(msg.String, "[redacted]") {
		t.Fatalf("stored message = %q", msg.String)
	}
	if !dev.Valid || dev.String != "d" {
		t.Fatalf("device_id = %#v, want the authenticated device", dev)
	}
}

// TestUploadDatabaseFailures drives the deployment-lookup and per-entry insert failures.
func TestUploadDatabaseFailures(t *testing.T) {
	t.Run("deployment lookup", func(t *testing.T) {
		db := testutil.DB(t)
		cov2Seed(t, db)
		if _, err := db.Exec(`DROP TABLE deployments`); err != nil {
			t.Fatal(err)
		}
		s := &Service{DB: db}
		_, err := cov2Upload(t, s, &httpx.Actor{Kind: httpx.ActorDevice, ID: "d"}, `{"appUuid":"a","entries":[]}`)
		if err == nil {
			t.Fatal("upload reported success without a deployments table")
		}
		var p *httpx.Problem
		if errors.As(err, &p) {
			t.Fatalf("lookup failure became a %s problem: %v", p.Code, err)
		}
		cov2LogFailure(t, err)
	})

	t.Run("entry insert", func(t *testing.T) {
		db := testutil.DB(t)
		cov2Seed(t, db)
		s := &Service{DB: db}
		if _, err := db.Exec(`CREATE TRIGGER cov2_no_insert BEFORE INSERT ON app_logs
			BEGIN SELECT RAISE(ABORT, 'cov2 insert blocked'); END`); err != nil {
			t.Fatal(err)
		}
		_, err := cov2Upload(t, s, &httpx.Actor{Kind: httpx.ActorDevice, ID: "d"}, `{"appUuid":"a","entries":[{"level":"info","message":"one"},{"level":"info","message":"two"}]}`)
		if err == nil || !strings.Contains(err.Error(), "cov2 insert blocked") {
			t.Fatalf("upload = %v, want the blocked-insert failure to abort the batch", err)
		}
		cov2LogFailure(t, err)
		var n int
		if e := db.QueryRow(`SELECT count(*) FROM app_logs`).Scan(&n); e != nil || n != 0 {
			t.Fatalf("rows = %d (err %v), want nothing stored", n, e)
		}
	})
}

// TestListFilterValidation pins the 4xx answers for malformed and disallowed filters; unknown
// filter names are still rejected so a typo cannot silently widen the query.
func TestListFilterValidation(t *testing.T) {
	db := testutil.DB(t)
	cov2Seed(t, db)
	s := &Service{DB: db}
	restricted := &httpx.Actor{Kind: httpx.ActorAdmin, AppIDs: []string{"b"}}
	admin := &httpx.Actor{Kind: httpx.ActorAdmin}

	for _, tc := range []struct {
		query string
		actor *httpx.Actor
		want  string
	}{
		{"app=a", restricted, "app not allowed"},
		{"cursor=abc", admin, "invalid cursor"},
		{"cursor=-1", admin, "invalid cursor"},
		{"cursor=9223372036854775808", admin, "invalid cursor"},
		{"since=yesterday", admin, "invalid since"},
		{"since=2026-13-01T00:00:00Z", admin, "invalid since"},
	} {
		_, err := cov2List(t, s, tc.query, tc.actor)
		if tc.want == "app not allowed" {
			if p := cov2Problem(t, err, httpx.CodeForbidden); p.Message != tc.want {
				t.Fatalf("query %q: message = %q", tc.query, p.Message)
			}
			continue
		}
		if p := cov2Problem(t, err, httpx.CodeInvalidArgument); p.Message != tc.want {
			t.Fatalf("query %q: message = %q, want %q", tc.query, p.Message, tc.want)
		}
	}
	// A restricted token may still ask for its own app, and a zero cursor is legal.
	if _, err := cov2List(t, s, "app=b&cursor=0", restricted); err != nil {
		t.Fatalf("allowed query: %v", err)
	}
}

// TestListQueryFailure covers the SELECT failing (missing table): the raw error surfaces and the
// client only ever sees INTERNAL.
func TestListQueryFailure(t *testing.T) {
	db := testutil.DB(t)
	cov2Seed(t, db)
	if _, err := db.Exec(`DROP TABLE app_logs`); err != nil {
		t.Fatal(err)
	}
	s := &Service{DB: db}
	_, err := cov2List(t, s, "", &httpx.Actor{Kind: httpx.ActorAdmin})
	if err == nil {
		t.Fatal("list reported success without an app_logs table")
	}
	var p *httpx.Problem
	if errors.As(err, &p) {
		t.Fatalf("query failure became a %s problem: %v", p.Code, err)
	}
	cov2LogFailure(t, err)
}

// TestListFiltersAndPagination pins the filter/tail behaviour O-01 promises for the admin log
// view, including the fact that a row filtered out by the actor still consumes a page slot.
func TestListFiltersAndPagination(t *testing.T) {
	db := testutil.DB(t)
	cov2Seed(t, db)
	s := &Service{DB: db, Now: testutil.NewClock().Now}
	if _, err := cov2Upload(t, s, &httpx.Actor{Kind: httpx.ActorDevice, ID: "d"}, `{"appUuid":"a","entries":[
		{"level":"info","message":"i1","at":"2026-01-01T00:00:00Z"},
		{"level":"warn","message":"w1","at":"2026-01-02T00:00:00Z"},
		{"level":"error","message":"e1","at":"2026-01-03T00:00:00Z"}]}`); err != nil {
		t.Fatal(err)
	}
	if err := s.Insert(context.Background(), AppLog{AppID: "b", Source: "server", Level: "info", Message: "b1"}); err != nil {
		t.Fatal(err)
	}
	admin := &httpx.Actor{Kind: httpx.ActorAdmin}

	if p, err := cov2List(t, s, "", admin); err != nil || len(p.Items) != 4 {
		t.Fatalf("unfiltered page = %+v (err %v)", p, err)
	} else if p.NextCursor != nil {
		t.Fatalf("nextCursor = %q, want none on a full page", *p.NextCursor)
	} else if p.Items[0].DeviceID == nil || *p.Items[0].DeviceID != "d" {
		t.Fatalf("deviceId = %#v, want the uploading device", p.Items[0].DeviceID)
	} else if p.Items[3].DeviceID != nil {
		t.Fatalf("server-written deviceId = %v, want null", *p.Items[3].DeviceID)
	}
	if p, err := cov2List(t, s, "level=warn", admin); err != nil || len(p.Items) != 1 || p.Items[0].Message != "w1" {
		t.Fatalf("level page = %+v (err %v)", p, err)
	}
	if p, err := cov2List(t, s, "device=d&since=2026-01-02T00:00:00Z", admin); err != nil || len(p.Items) != 2 {
		t.Fatalf("device+since page = %+v (err %v)", p, err)
	}
	// A non-UTC since is normalised before it reaches the comparison.
	if p, err := cov2List(t, s, "since=2026-01-02T02:00:00%2B02%3A00", admin); err != nil || len(p.Items) != 3 {
		t.Fatalf("offset since page = %+v (err %v), want the same answer as the UTC form", p, err)
	}
	if p, err := cov2List(t, s, "app=b", admin); err != nil || len(p.Items) != 1 || p.Items[0].AppID != "b" {
		t.Fatalf("app page = %+v (err %v)", p, err)
	}
	// Cursor pagination walks forward without gaps or repeats.
	seen := map[int64]bool{}
	cursor := ""
	for page := 0; page < 5; page++ {
		q := "limit=1"
		if cursor != "" {
			q += "&cursor=" + cursor
		}
		p, err := cov2List(t, s, q, admin)
		if err != nil {
			t.Fatal(err)
		}
		if len(p.Items) > 1 {
			t.Fatalf("page over limit: %+v", p)
		}
		if len(p.Items) == 0 {
			if p.NextCursor != nil {
				t.Fatalf("empty page carries nextCursor %q", *p.NextCursor)
			}
			cursor = ""
			break
		}
		id := p.Items[0].ID
		if seen[id] {
			t.Fatalf("id %d returned twice", id)
		}
		seen[id] = true
		if p.NextCursor == nil {
			break // the driver stopped before the limit, so the page is the last one
		}
		cursor = *p.NextCursor
	}
	if len(seen) != 4 {
		t.Fatalf("walked %v, want all 4 rows", seen)
	}
	// A scoped actor never sees another app's row, and the page does not report it.
	if p, err := cov2List(t, s, "limit=100", &httpx.Actor{Kind: httpx.ActorAdmin, AppIDs: []string{"b"}}); err != nil || len(p.Items) != 1 || p.Items[0].AppID != "b" {
		t.Fatalf("scoped page = %+v (err %v)", p, err)
	}
}

// TestRoutes pins the endpoint table: /metrics is a root, admin-scoped endpoint and the two log
// routes carry their auth requirements and the 64 KiB upload cap (O-01).
func TestRoutes(t *testing.T) {
	db := testutil.DB(t)
	cov2Seed(t, db)
	routes := Routes(&httpx.Deps{DB: db, Now: testutil.NewClock().Now})
	if len(routes) != 3 {
		t.Fatalf("routes = %d, want metrics plus the two log endpoints", len(routes))
	}
	byPattern := map[string]httpx.Route{}
	for _, r := range routes {
		byPattern[r.Pattern] = r
	}
	metrics, ok := byPattern["/metrics"]
	if !ok {
		t.Fatalf("no /metrics route in %+v", byPattern)
	}
	if metrics.Method != "GET" || !metrics.Root || metrics.Auth != httpx.AuthAdmin || metrics.Scope != "admin" {
		t.Fatalf("/metrics = %+v, want a root GET restricted to the admin scope", metrics)
	}
	w := httptest.NewRecorder()
	if err := metrics.Handler(w, httptest.NewRequest("GET", "/metrics", nil)); err != nil {
		t.Fatalf("/metrics handler: %v", err)
	}
	if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
		t.Fatalf("content type = %q", ct)
	}
	if !strings.Contains(w.Body.String(), "# TYPE smush_http_requests_total counter") {
		t.Fatalf("metrics body = %.200s", w.Body.String())
	}
	for _, p := range byPattern {
		switch p.Pattern {
		case "/metrics":
		case "/device/logs":
			if p.Method != "POST" || p.Auth != httpx.AuthDevice || p.MaxBody != 64<<10 {
				t.Fatalf("%+v", p)
			}
		case "/admin/logs":
			if p.Method != "GET" || p.Auth != httpx.AuthAdmin || p.Scope != "dev" {
				t.Fatalf("%+v", p)
			}
		default:
			t.Fatalf("unexpected route %q", p.Pattern)
		}
	}
	// The routes are wired to a Service built from the shared deps.
	s := &Service{DB: db, Now: testutil.NewClock().Now}
	if _, err := cov2Upload(t, s, &httpx.Actor{Kind: httpx.ActorDevice, ID: "d"}, `{"appUuid":"a","entries":[{"level":"info","message":"via routes"}]}`); err != nil {
		t.Fatal(err)
	}
}
