package providers

// Second coverage pass for internal/providers, part 1: the registry (registration validation, base
// URL normalization, private-host classification, storage round trip and failure handling) and the
// admin surface of the routes. V-03 names the registry and its allowlisted request shape; M1-R-017
// names the credential transport policy, whose registration matrix is already pinned in
// transport_security_test.go and is not repeated here.

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/testutil"
)

// cov2Admin is the actor the admin routes expect.
var cov2Admin = &httpx.Actor{Kind: httpx.ActorAdmin, ID: "fake-admin", Scopes: []string{"admin"}}

// cov2Registry is a registry over a fresh migrated database.
func cov2Registry(t *testing.T) (*Registry, *sql.DB) {
	t.Helper()
	db := testutil.DB(t)
	return NewRegistry(db, nil), db
}

// cov2Call runs the first route with the given pattern.
func cov2Call(t *testing.T, routes []httpx.Route, method, pattern string, actor *httpx.Actor, target string, body io.Reader, contentType string, path map[string]string) (int, *httptest.ResponseRecorder, error) {
	t.Helper()
	for _, rt := range routes {
		if rt.Pattern != pattern || rt.Method != method {
			continue
		}
		req := httptest.NewRequest(rt.Method, target, body)
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		for k, v := range path {
			req.SetPathValue(k, v)
		}
		if actor != nil {
			req = req.WithContext(httpx.WithActor(req.Context(), actor))
		}
		w := httptest.NewRecorder()
		err := rt.Handler(w, req)
		return w.Code, w, err
	}
	t.Fatalf("route %s not wired", pattern)
	return 0, nil, nil
}

// TestAdminProviderRouteLifecycle walks the console/CLI surface: register, list, re-register, probe,
// delete, and the NOT_FOUND an unknown alias must produce on both probe and delete.
func TestAdminProviderRouteLifecycle(t *testing.T) {
	ctx := context.Background()
	reg, db := cov2Registry(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/models" {
			t.Errorf("probe request %s %s", r.Method, r.URL.Path)
		}
		io.WriteString(w, `{"data":[{"id":"m"}]}`)
	}))
	defer srv.Close()
	svc := &Service{Reg: reg, Secrets: resolver{}, HTTP: func(Provider) *http.Client { return srv.Client() }}
	routes := Routes(reg, svc)

	// An empty registry lists an empty array, not null, so console clients can iterate blindly.
	status, w, err := cov2Call(t, routes, "GET", "/admin/providers", cov2Admin, "/admin/providers", nil, "", nil)
	if err != nil || status != 200 {
		t.Fatalf("empty list: status=%d err=%v", status, err)
	}
	var page struct {
		Items []Provider `json:"items"`
	}
	if e := json.Unmarshal(w.Body.Bytes(), &page); e != nil {
		t.Fatal(e)
	}
	if page.Items == nil || len(page.Items) != 0 {
		t.Fatalf("empty list payload: %s", w.Body.String())
	}

	// Register an llm alias; the response is the stored row with the base URL normalized.
	body := `{"alias":"main","kind":"llm","driver":"openai","baseUrl":"` + srv.URL + `","model":"m","secretName":"vault","options":{"allowPrivate":true,"timeoutMs":5000}}`
	status, w, err = cov2Call(t, routes, "POST", "/admin/providers", cov2Admin, "/admin/providers", strings.NewReader(body), "application/json", nil)
	if err != nil || status != 200 {
		t.Fatalf("create: status=%d err=%v body=%s", status, err, w.Body.String())
	}
	var created Provider
	if e := json.Unmarshal(w.Body.Bytes(), &created); e != nil {
		t.Fatal(e)
	}
	if created.ID == "" || created.Alias != "main" || !strings.HasSuffix(created.BaseURL, "/v1") || created.Options["timeoutMs"] != float64(5000) {
		t.Fatalf("created row: %+v", created)
	}
	// An unknown field in the registration body is refused, keeping the shape allowlisted.
	if _, _, err := cov2Call(t, routes, "POST", "/admin/providers", cov2Admin, "/admin/providers", strings.NewReader(`{"alias":"x","kind":"llm","driver":"fake","model":"m","headers":{"a":"b"}}`), "application/json", nil); code(t, err) != httpx.CodeInvalidArgument {
		t.Fatalf("unknown field accepted: %v", err)
	}
	// The fake driver is accepted without a base URL at all.
	if _, _, err := cov2Call(t, routes, "POST", "/admin/providers", cov2Admin, "/admin/providers", strings.NewReader(`{"alias":"stub","kind":"stt","driver":"fake","model":"demo"}`), "application/json", nil); err != nil {
		t.Fatal(err)
	}
	// A malformed body and an invalid configuration are both client errors.
	if _, _, err := cov2Call(t, routes, "POST", "/admin/providers", cov2Admin, "/admin/providers", strings.NewReader(`{"alias":`), "application/json", nil); code(t, err) != httpx.CodeInvalidArgument {
		t.Fatalf("bad json: %v", err)
	}
	if _, _, err := cov2Call(t, routes, "POST", "/admin/providers", cov2Admin, "/admin/providers", strings.NewReader(`{"alias":"main","kind":"tts","driver":"openai","baseUrl":"https://x.test","model":"m"}`), "application/json", nil); code(t, err) != httpx.CodeInvalidArgument {
		t.Fatalf("bad kind: %v", err)
	}
	// An unknown alias cannot be probed.
	if _, _, err := cov2Call(t, routes, "POST", "/admin/providers/{alias}/probe", cov2Admin, "/admin/providers/nope/probe", nil, "", map[string]string{"alias": "nope"}); code(t, err) != httpx.CodeNotFound {
		t.Fatalf("probe unknown: %v", err)
	}
	// Probing the openai alias reports reachability only; unprobed features stay null.
	status, w, err = cov2Call(t, routes, "POST", "/admin/providers/{alias}/probe", cov2Admin, "/admin/providers/main/probe", nil, "", map[string]string{"alias": "main"})
	if err != nil || status != 200 {
		t.Fatalf("probe: status=%d err=%v", status, err)
	}
	var probe map[string]any
	if e := json.Unmarshal(w.Body.Bytes(), &probe); e != nil {
		t.Fatal(e)
	}
	if probe["reachable"] != true || probe["chat"] != nil || probe["streaming"] != nil || probe["toolCalls"] != nil {
		t.Fatalf("openai probe payload: %v", probe)
	}
	// Two list items, ordered by alias.
	if _, w, err = cov2Call(t, routes, "GET", "/admin/providers", cov2Admin, "/admin/providers", nil, "", nil); err != nil {
		t.Fatal(err)
	}
	page.Items = nil
	if e := json.Unmarshal(w.Body.Bytes(), &page); e != nil || len(page.Items) != 2 || page.Items[0].Alias != "main" || page.Items[1].Alias != "stub" {
		t.Fatalf("list payload: %+v %v", page.Items, e)
	}
	for _, alias := range []string{"main", "stub", "ghost"} {
		status, _, err = cov2Call(t, routes, "DELETE", "/admin/providers/{alias}", cov2Admin, "/admin/providers/"+alias, nil, "", map[string]string{"alias": alias})
		if alias == "ghost" {
			if code(t, err) != httpx.CodeNotFound {
				t.Fatalf("delete unknown: %v", err)
			}
			continue
		}
		if err != nil || status != 204 {
			t.Fatalf("delete %s: status=%d err=%v", alias, status, err)
		}
	}
	var rows int
	if e := db.QueryRow(`SELECT count(*) FROM providers`).Scan(&rows); e != nil {
		t.Fatal(e)
	}
	if rows != 0 {
		t.Fatalf("%d rows left after deleting every alias", rows)
	}
	// A proxy call for a deleted alias is NOT_FOUND, not a stale cached provider.
	if _, err := svc.Chat(ctx, "main", ChatRequest{}); code(t, err) != httpx.CodeNotFound {
		t.Fatalf("chat after delete: %v", err)
	}
}

// TestUpsertValidationRejections pins the allowlisted registration shape (V-03): the alias grammar,
// the two kinds, the two drivers, a mandatory model and a secret reference shaped like a name.
func TestUpsertValidationRejections(t *testing.T) {
	ctx := context.Background()
	long := strings.Repeat("a", 65)
	for _, tc := range []struct {
		name string
		p    Provider
	}{
		{"empty alias", Provider{Alias: "", Kind: "llm", Driver: "fake", Model: "m"}},
		{"uppercase alias", Provider{Alias: "Main", Kind: "llm", Driver: "fake", Model: "m"}},
		{"alias starting with a separator", Provider{Alias: "-main", Kind: "llm", Driver: "fake", Model: "m"}},
		{"alias too long", Provider{Alias: long, Kind: "llm", Driver: "fake", Model: "m"}},
		{"alias with a slash", Provider{Alias: "a/b", Kind: "llm", Driver: "fake", Model: "m"}},
		{"alias with a space", Provider{Alias: "a b", Kind: "llm", Driver: "fake", Model: "m"}},
		{"unknown kind", Provider{Alias: "a", Kind: "tts", Driver: "fake", Model: "m"}},
		{"empty kind", Provider{Alias: "a", Kind: "", Driver: "fake", Model: "m"}},
		{"unknown driver", Provider{Alias: "a", Kind: "llm", Driver: "anthropic", Model: "m"}},
		{"empty driver", Provider{Alias: "a", Kind: "llm", Driver: "", Model: "m"}},
		{"empty model", Provider{Alias: "a", Kind: "llm", Driver: "fake", Model: ""}},
		{"secret name with a space", Provider{Alias: "a", Kind: "llm", Driver: "fake", Model: "m", SecretName: "not a name"}},
		{"secret name too long", Provider{Alias: "a", Kind: "llm", Driver: "fake", Model: "m", SecretName: long}},
		{"secret name with a path", Provider{Alias: "a", Kind: "llm", Driver: "fake", Model: "m", SecretName: "../etc/passwd"}},
		{"openai without a base URL", Provider{Alias: "a", Kind: "llm", Driver: "openai", Model: "m"}},
		{"openai with a scheme-less base URL", Provider{Alias: "a", Kind: "llm", Driver: "openai", BaseURL: "example.com", Model: "m"}},
		{"openai with a query in the base URL", Provider{Alias: "a", Kind: "llm", Driver: "openai", BaseURL: "https://x.test?a=1", Model: "m"}},
		{"openai with credentials in the base URL", Provider{Alias: "a", Kind: "llm", Driver: "openai", BaseURL: "https://u:p@x.test", Model: "m"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reg, db := cov2Registry(t)
			if err := reg.Upsert(ctx, tc.p); code(t, err) != httpx.CodeInvalidArgument {
				t.Fatalf("accepted: %v", err)
			}
			var n int
			if e := db.QueryRow(`SELECT count(*) FROM providers`).Scan(&n); e != nil {
				t.Fatal(e)
			}
			if n != 0 {
				t.Fatalf("rejected registration left %d rows", n)
			}
		})
	}
	// The grammar boundary: 64 characters are legal, and dots/underscores/dashes inside are legal.
	reg, _ := cov2Registry(t)
	if err := reg.Upsert(ctx, Provider{Alias: strings.Repeat("z", 64), Kind: "llm", Driver: "fake", Model: "m"}); err != nil {
		t.Fatalf("64 character alias: %v", err)
	}
	if err := reg.Upsert(ctx, Provider{Alias: "a_b-c.d0", Kind: "stt", Driver: "fake", Model: "m"}); err != nil {
		t.Fatalf("punctuation alias: %v", err)
	}
}

// TestUpsertReplacesInPlace pins that re-registering an alias updates it rather than duplicating it,
// keeps the row id stable, and leaves created_at alone.
func TestUpsertReplacesInPlace(t *testing.T) {
	ctx := context.Background()
	clk := testutil.NewClock()
	db := testutil.DB(t)
	reg := NewRegistry(db, clk.Now)
	if err := reg.Upsert(ctx, Provider{Alias: "main", Kind: "llm", Driver: "openai", BaseURL: "https://a.test", Model: "one", Options: map[string]any{"temperature": 0.2}}); err != nil {
		t.Fatal(err)
	}
	first, err := reg.Get(ctx, "main")
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Options) != 1 {
		t.Fatalf("stored options: %+v", first.Options)
	}
	var createdBefore, idBefore string
	if err := db.QueryRow(`SELECT created_at, id FROM providers WHERE alias='main'`).Scan(&createdBefore, &idBefore); err != nil {
		t.Fatal(err)
	}
	clk.Advance(time.Hour)
	// The next registration omits options entirely, which must clear them rather than merge.
	if err := reg.Upsert(ctx, Provider{Alias: "main", Kind: "stt", Driver: "openai", BaseURL: "https://b.test/v1", Model: "two", SecretName: "key"}); err != nil {
		t.Fatal(err)
	}
	second, err := reg.Get(ctx, "main")
	if err != nil {
		t.Fatal(err)
	}
	if second.ID != idBefore {
		t.Fatalf("alias changed row identity: %s -> %s", idBefore, second.ID)
	}
	if second.Kind != "stt" || second.BaseURL != "https://b.test/v1" || second.Model != "two" || second.SecretName != "key" {
		t.Fatalf("row not replaced: %+v", second)
	}
	if second.Options == nil || len(second.Options) != 0 {
		t.Fatalf("options survived re-registration: %+v", second.Options)
	}
	var createdAfter, updatedAfter string
	if err := db.QueryRow(`SELECT created_at, updated_at FROM providers WHERE alias='main'`).Scan(&createdAfter, &updatedAfter); err != nil {
		t.Fatal(err)
	}
	if createdAfter != createdBefore {
		t.Fatalf("created_at moved: %s -> %s", createdBefore, createdAfter)
	}
	if updatedAfter == createdBefore {
		t.Fatal("updated_at did not move")
	}
	// Normalization is idempotent, so re-registering a value read back is stable.
	if err := reg.Upsert(ctx, second); err != nil {
		t.Fatalf("re-registering a stored row: %v", err)
	}
	again, err := reg.Get(ctx, "main")
	if err != nil || again.BaseURL != second.BaseURL {
		t.Fatalf("normalization not idempotent: %q vs %q (%v)", again.BaseURL, second.BaseURL, err)
	}
}

// TestNewRegistryDefaultsClock: wiring may pass no time source, in which case registrations are
// stamped with wall time rather than left empty.
func TestNewRegistryDefaultsClock(t *testing.T) {
	db := testutil.DB(t)
	reg := NewRegistry(db, nil)
	if reg.now == nil {
		t.Fatal("NewRegistry left the time source unset")
	}
	if err := reg.Upsert(context.Background(), Provider{Alias: "a", Kind: "llm", Driver: "fake", Model: "m"}); err != nil {
		t.Fatal(err)
	}
	var created, updated string
	if err := db.QueryRow(`SELECT created_at, updated_at FROM providers WHERE alias='a'`).Scan(&created, &updated); err != nil {
		t.Fatal(err)
	}
	stamp, e := time.Parse(time.RFC3339Nano, created)
	if e != nil {
		t.Fatalf("created_at %q is not RFC3339Nano: %v", created, e)
	}
	if time.Since(stamp) > time.Minute || updated != created {
		t.Fatalf("default clock stamps %q/%q", created, updated)
	}
}

// TestUpsertRejectsUnencodableOptions: options are stored as one JSON document, so a value that
// cannot be encoded must be refused instead of half-written.
func TestUpsertRejectsUnencodableOptions(t *testing.T) {
	reg, db := cov2Registry(t)
	err := reg.Upsert(context.Background(), Provider{Alias: "a", Kind: "llm", Driver: "fake", Model: "m", Options: map[string]any{"fn": func() {}}})
	if code(t, err) != httpx.CodeInvalidArgument || !strings.Contains(err.Error(), "options") {
		t.Fatalf("unencodable options: %v", err)
	}
	var n int
	if e := db.QueryRow(`SELECT count(*) FROM providers`).Scan(&n); e != nil {
		t.Fatal(e)
	}
	if n != 0 {
		t.Fatalf("%d rows written for a rejected document", n)
	}
}

// TestRegistryErrorsWhenTheTableIsGone: every registry operation surfaces the storage failure; none
// of them turns a missing table into an empty list or a silent success.
func TestRegistryErrorsWhenTheTableIsGone(t *testing.T) {
	ctx := context.Background()
	reg, db := cov2Registry(t)
	if err := reg.Upsert(ctx, Provider{Alias: "a", Kind: "llm", Driver: "fake", Model: "m"}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DROP TABLE providers`); err != nil {
		t.Fatal(err)
	}
	if err := reg.Upsert(ctx, Provider{Alias: "b", Kind: "llm", Driver: "fake", Model: "m"}); err == nil {
		t.Fatal("upsert succeeded against a dropped table")
	}
	if p, err := reg.Get(ctx, "a"); p.Alias != "" || err == nil {
		t.Fatalf("get against a dropped table: %+v %v", p, err)
	}
	if v, err := reg.List(ctx); v != nil || err == nil {
		t.Fatalf("list against a dropped table: %+v %v", v, err)
	}
	if err := reg.Delete(ctx, "a"); err == nil {
		t.Fatal("delete reported success against a dropped table")
	}
}

func TestDeleteReportsUnknownAlias(t *testing.T) {
	ctx := context.Background()
	reg, db := cov2Registry(t)
	if err := reg.Delete(ctx, "ghost"); code(t, err) != httpx.CodeNotFound {
		t.Fatalf("delete of an unknown alias: %v", err)
	}
	if err := reg.Upsert(ctx, Provider{Alias: "a", Kind: "llm", Driver: "fake", Model: "m"}); err != nil {
		t.Fatal(err)
	}
	if err := reg.Delete(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	// Deleting twice is NOT_FOUND, not a silent success.
	if err := reg.Delete(ctx, "a"); code(t, err) != httpx.CodeNotFound {
		t.Fatalf("second delete: %v", err)
	}
	if err := reg.Delete(ctx, ""); code(t, err) != httpx.CodeNotFound {
		t.Fatalf("delete with an empty alias: %v", err)
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM providers`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("%d rows left", n)
	}
}

// cov2RawRow writes a provider row straight into the table, bypassing Upsert, so a test can place a
// row the current writer would never produce.
func cov2RawRow(t *testing.T, db *sql.DB, id, alias, kind, driver, base, model, secret, options string) {
	t.Helper()
	var b, s any
	if base != "" {
		b = base
	}
	if secret != "" {
		s = secret
	}
	if _, err := db.Exec(`INSERT INTO providers(id,alias,kind,driver,base_url,model,secret_name,options,created_at,updated_at)
VALUES(?,?,?,?,?,?,?,?, 'now','now')`, id, alias, kind, driver, b, model, s, options); err != nil {
		t.Fatal(err)
	}
}

// TestGetAndListRejectStoredGarbage: base_url/secret_name are nullable and options is a JSON
// document; a row that predates the current writer must not decode into a usable provider.
func TestGetAndListRejectStoredGarbage(t *testing.T) {
	ctx := context.Background()
	reg, db := cov2Registry(t)
	cov2RawRow(t, db, "p1", "nulls", "llm", "openai", "", "m", "", "{}")
	p, err := reg.Get(ctx, "nulls")
	if err != nil || p.BaseURL != "" || p.SecretName != "" || p.Options == nil || len(p.Options) != 0 {
		t.Fatalf("null columns: %+v %v", p, err)
	}
	// A non-JSON options document is refused, and it breaks a list containing it too.
	cov2RawRow(t, db, "p2", "broken", "llm", "openai", "https://a.test/v1", "m", "vault", "not-json")
	// The row decodes into a partly filled struct, but the decode error is what callers see; the
	// api layer never looks at the value when err is set.
	if _, err := reg.Get(ctx, "broken"); err == nil {
		t.Fatal("corrupt options accepted")
	}
	if v, err := reg.List(ctx); v != nil || err == nil {
		t.Fatalf("list tolerated a corrupt row: %+v %v", v, err)
	}
	// The wrong JSON type is refused just as strictly.
	if _, err := db.Exec(`UPDATE providers SET options='[]' WHERE alias='broken'`); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Get(ctx, "broken"); err == nil {
		t.Fatal("options array decoded into a map")
	}
	if v, err := reg.List(ctx); v != nil || err == nil {
		t.Fatalf("list tolerated a wrongly typed options document: %+v %v", v, err)
	}
	// An unknown alias is a NOT_FOUND problem, not an empty provider.
	if p, err := reg.Get(ctx, "ghost"); code(t, err) != httpx.CodeNotFound || p.Alias != "" {
		t.Fatalf("unknown alias: %+v %v", p, err)
	}
}

func TestListOrderingAndEmptyResult(t *testing.T) {
	ctx := context.Background()
	reg, _ := cov2Registry(t)
	v, err := reg.List(ctx)
	if err != nil || v == nil || len(v) != 0 {
		t.Fatalf("empty registry list=%+v err=%v", v, err)
	}
	for _, alias := range []string{"zebra", "alpha", "m4a-stt"} {
		if err := reg.Upsert(ctx, Provider{Alias: alias, Kind: "llm", Driver: "fake", Model: "m"}); err != nil {
			t.Fatal(err)
		}
	}
	v, err = reg.List(ctx)
	if err != nil || len(v) != 3 {
		t.Fatalf("list=%d err=%v", len(v), err)
	}
	want := []string{"alpha", "m4a-stt", "zebra"}
	for i, a := range want {
		if v[i].Alias != a {
			t.Fatalf("list order %v, want %v", []string{v[0].Alias, v[1].Alias, v[2].Alias}, want)
		}
	}
	// The list projection is the same shape Get returns, so a console can render either.
	one, err := reg.Get(ctx, "alpha")
	if err != nil || !reflect.DeepEqual(one, v[0]) {
		t.Fatalf("list row differs from get: %+v %+v %v", v[0], one, err)
	}
}

// TestRegistryConcurrentAccess pins that one *Registry is safe to share between request handlers,
// which is how the api wires it.
func TestRegistryConcurrentAccess(t *testing.T) {
	ctx := context.Background()
	reg, db := cov2Registry(t)
	const writers = 8
	var wg sync.WaitGroup
	for i := 0; i < writers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			alias := "worker-" + strconv.Itoa(i)
			for round := 0; round < 4; round++ {
				if e := reg.Upsert(ctx, Provider{Alias: alias, Kind: "llm", Driver: "fake", Model: "m", Options: map[string]any{"round": round}}); e != nil {
					t.Errorf("upsert %s: %v", alias, e)
					return
				}
				if p, e := reg.Get(ctx, alias); e != nil || p.Model != "m" {
					t.Errorf("get %s: %+v %v", alias, p, e)
					return
				}
			}
		}(i)
	}
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for round := 0; round < 8; round++ {
				if v, e := reg.List(ctx); e != nil || v == nil {
					t.Errorf("list: %+v %v", v, e)
					return
				}
			}
		}()
	}
	wg.Wait()
	v, err := reg.List(ctx)
	if err != nil || len(v) != writers {
		t.Fatalf("after concurrent writes: %d rows err=%v", len(v), err)
	}
	for _, p := range v {
		if p.Options["round"] != float64(3) {
			t.Errorf("%s kept stale options %+v", p.Alias, p.Options)
		}
	}
	var rows int
	if err := db.QueryRow(`SELECT count(*) FROM providers`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != writers {
		t.Fatalf("%d rows, want one per alias", rows)
	}
}

func TestNormalizeBaseURLRejections(t *testing.T) {
	for _, tc := range []struct{ name, in string }{
		{"empty", ""},
		{"whitespace", "   "},
		{"no scheme", "example.com"},
		{"file scheme", "file:///etc/passwd"},
		{"gopher scheme", "gopher://example.com"},
		{"userinfo", "https://user:pw@example.com"},
		{"query", "https://example.com?x=1"},
		{"fragment", "https://example.com#f"},
		{"space in host", "https://exa mple.com"},
		{"control character", "https://exa\x01mple.com"},
		{"unbalanced ipv6", "http://[::1"},
		{"port not a number", "https://example.com:notaport"},
		{"host and port without scheme", "127.0.0.1:8080"},
		{"scheme only", "https://"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := normalizeBaseURL(tc.in)
			if got != "" || code(t, err) != httpx.CodeInvalidArgument {
				t.Fatalf("accepted %q as %q (%v)", tc.in, got, err)
			}
		})
	}
	for _, tc := range []struct{ in, want string }{
		{"https://example.com", "https://example.com/v1"},
		{"https://example.com/", "https://example.com/v1"},
		{"https://example.com/a/b/", "https://example.com/a/b/v1"},
		{"https://example.com/v1", "https://example.com/v1"},
		{"http://127.0.0.1:9/v1/", "http://127.0.0.1:9/v1"},
		{"  https://example.com/v1  ", "https://example.com/v1"},
	} {
		got, err := normalizeBaseURL(tc.in)
		if err != nil || got != tc.want {
			t.Errorf("normalizeBaseURL(%q) = %q, %v; want %q", tc.in, got, err, tc.want)
		}
	}
}

func TestPrivateHostClassification(t *testing.T) {
	for _, tc := range []struct {
		host string
		want bool
	}{
		{"", false},
		{"localhost", true},
		{"LOCALHOST", true},
		{"LocalHost", true},
		{"localhost.localdomain", false},
		{"127.0.0.1", true},
		{"127.5.5.5", true},
		{"::1", true},
		{"0.0.0.0", false},
		{"::", false},
		{"10.1.2.3", true},
		{"172.16.0.1", true},
		{"172.32.0.1", false},
		{"192.168.1.1", true},
		{"169.254.1.1", false},
		{"100.64.0.1", false},
		{"8.8.8.8", false},
		{"fd00::1", true},
		{"fe80::1", false},
		{"fe80::1%eth0", false},
		{"ff02::1", false},
		{"::ffff:127.0.0.1", true},
		{"::ffff:8.8.8.8", false},
		{"[::1]", false},
		{"example.com", false},
	} {
		if got := privateHost(tc.host); got != tc.want {
			t.Errorf("privateHost(%q) = %v, want %v", tc.host, got, tc.want)
		}
	}
}
