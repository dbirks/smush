package connections

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/testutil"
)

// SEC-02 coverage for the registry: the validation and normalisation rules a policy must pass, the
// failure paths of the database layer (mapped to problems, never to a silent "not found"), corrupt
// stored rows, and the timestamp/JSON storage shape. The dialer policy lives in coverage5_test.go
// and the broker and HTTP surface in coverage3/coverage4.

func cov2Conn(alias string) Connection {
	return Connection{
		Alias:        alias,
		Origin:       "https://api.example.com",
		PathPrefixes: []string{"/v1"},
		Methods:      []string{"get"},
		AppIDs:       []string{"app-1"},
	}
}

// cov2RawRow inserts one connection row verbatim, bypassing Upsert, so stored data can be made as
// broken as a hand-edited or half-migrated database would be.
func cov2RawRow(t *testing.T, db *sql.DB, cols map[string]string) {
	t.Helper()
	names := []string{"id", "alias", "origin", "path_prefixes", "methods", "inject", "allowed_cidrs",
		"app_ids", "created_at", "updated_at"}
	vals := map[string]string{
		"id": "cov2-id", "alias": "cov2", "origin": "https://api.example.com", "path_prefixes": `["/v1"]`,
		"methods": `["GET"]`, "inject": `{}`, "allowed_cidrs": `[]`, "app_ids": `[]`,
		"created_at": "2026-01-01T00:00:00Z", "updated_at": "2026-01-01T00:00:00Z",
	}
	var placeholders []string
	var args []any
	for _, n := range names {
		v, ok := cols[n]
		if !ok {
			v = vals[n]
		}
		placeholders = append(placeholders, "?")
		args = append(args, v)
	}
	query := `INSERT INTO connections (` + strings.Join(names, ", ") + `) VALUES (` + strings.Join(placeholders, ", ") + `)`
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatalf("raw row: %v", err)
	}
}

func TestCov2NewRegistryWithoutClockUsesWallTime(t *testing.T) {
	reg := NewRegistry(testutil.DB(t), nil)
	before := time.Now().Add(-time.Minute)
	saved, err := reg.Upsert(context.Background(), cov2Conn("clock"))
	if err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	if saved.CreatedAt.Before(before) || saved.UpdatedAt.Before(before) {
		t.Fatalf("timestamps = %v/%v, want recent wall-clock time", saved.CreatedAt, saved.UpdatedAt)
	}
	if saved.ID == "" {
		t.Fatal("Upsert returned no id")
	}
}

// TestCov2NormaliseOriginNoHost pins the "authority without a host" refusal (SEC-02: an
// unapproved/absent host must never be registered).
func TestCov2NormaliseOriginNoHost(t *testing.T) {
	for _, raw := range []string{"https://:8080", "http://", "https://?x=1"} {
		_, err := NormaliseOrigin(raw)
		if err == nil {
			t.Fatalf("NormaliseOrigin(%q) succeeded, want the no-host refusal", raw)
		}
		if errCode(err) != httpx.CodeInvalidArgument {
			t.Fatalf("NormaliseOrigin(%q) = %v, want INVALID_ARGUMENT", raw, err)
		}
		if !strings.Contains(err.Error(), "host") {
			t.Fatalf("NormaliseOrigin(%q) error = %v, want it to mention the host", raw, err)
		}
	}
}

// TestCov2PortHelpers pins the default-port and digit rules the normaliser relies on.
func TestCov2PortHelpers(t *testing.T) {
	for _, tc := range []struct {
		scheme, port string
		want         bool
	}{
		{"http", "80", true},
		{"http", "443", false},
		{"https", "443", true},
		{"https", "80", false},
		{"http", "8080", false},
		{"http", "abc", false},
		{"http", "", false},
	} {
		if got := isDefaultPort(tc.scheme, tc.port); got != tc.want {
			t.Fatalf("isDefaultPort(%q, %q) = %v, want %v", tc.scheme, tc.port, got, tc.want)
		}
	}
	for _, tc := range []struct {
		in   string
		want bool
	}{{"", false}, {"1", true}, {"65535", true}, {"1a", false}, {"-1", false}, {" 1", false}} {
		if got := allDigits(tc.in); got != tc.want {
			t.Fatalf("allDigits(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
	// Only the exact canonical default port is dropped; zero-padded or odd spellings survive, and
	// the rule is scheme-sensitive so an https origin cannot smuggle plain-http port 80 away.
	for _, tc := range []struct{ in, want string }{
		{"https://example.com:00443", "https://example.com:00443"},
		{"http://example.com:443", "http://example.com:443"},
		{"https://example.com:80", "https://example.com:80"},
		{"https://[::1]:8443", "https://[::1]:8443"},
		{"https://[2001:4860:4860::8888]:8443", "https://[2001:4860:4860::8888]:8443"},
	} {
		got, err := NormaliseOrigin(tc.in)
		if err != nil {
			t.Fatalf("NormaliseOrigin(%q): %v", tc.in, err)
		}
		if got != tc.want {
			t.Fatalf("NormaliseOrigin(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	// A bracketed IPv6 literal that carries its scheme's default port keeps its brackets when the
	// port is dropped, so the result is still a parseable origin.
	t.Run("ipv6 with the default port", func(t *testing.T) {
		for in, want := range map[string]string{
			"https://[2001:4860:4860::8888]:443": "https://[2001:4860:4860::8888]",
			"http://[::1]:80":                    "http://[::1]",
		} {
			got, err := NormaliseOrigin(in)
			if err != nil || got != want {
				t.Fatalf("NormaliseOrigin(%q) = %q, %v; want %q", in, got, err, want)
			}
			if _, err := NormaliseOrigin(got); err != nil {
				t.Fatalf("normalised origin %q does not parse again: %v", got, err)
			}
		}
	})
}

// TestCov2ApplyDefaults covers the storage-shape normalisation directly: an unset scalar gets the
// limit, and every JSON-backed slice ends up non-nil so encoded rows are arrays, not nulls.
func TestCov2ApplyDefaults(t *testing.T) {
	var c Connection
	c.applyDefaults()
	if c.MaxBytes != defaultMaxBytes || c.TimeoutMs != defaultTimeoutMs {
		t.Fatalf("defaults = %+v", c)
	}
	for name, s := range map[string][]string{"PathPrefixes": c.PathPrefixes, "Methods": c.Methods,
		"AllowedCIDRs": c.AllowedCIDRs, "AppIDs": c.AppIDs} {
		if s == nil {
			t.Fatalf("%s is nil after applyDefaults; it would encode as JSON null", name)
		}
	}
	// Explicit values survive untouched.
	full := Connection{MaxBytes: 10, TimeoutMs: 20, PathPrefixes: []string{"/a"}, Methods: []string{"GET"},
		AllowedCIDRs: []string{"10.0.0.0/8"}, AppIDs: []string{"app-1"}}
	full.applyDefaults()
	if full.MaxBytes != 10 || full.TimeoutMs != 20 || len(full.PathPrefixes) != 1 ||
		full.AllowedCIDRs[0] != "10.0.0.0/8" || full.AppIDs[0] != "app-1" {
		t.Fatalf("applyDefaults changed explicit values: %+v", full)
	}
}

// TestCov2UpsertRejectsPolicyAbuse pins SEC-02's registry side: every policy field that could widen
// what an app may reach is refused before anything is written.
func TestCov2UpsertRejectsPolicyAbuse(t *testing.T) {
	reg := NewRegistry(testutil.DB(t), testutil.NewClock().Now)
	ctx := context.Background()
	for _, tc := range []struct {
		name  string
		patch func(*Connection)
		want  string
	}{
		{"alias uppercase", func(c *Connection) { c.Alias = "Bad" }, "alias"},
		{"alias leading dash", func(c *Connection) { c.Alias = "-bad" }, "alias"},
		{"no prefixes", func(c *Connection) { c.PathPrefixes = nil }, "pathPrefix"},
		{"prefix without slash", func(c *Connection) { c.PathPrefixes = []string{"v1"} }, "pathPrefix"},
		{"protocol relative prefix", func(c *Connection) { c.PathPrefixes = []string{"//evil"} }, "pathPrefix"},
		{"traversal prefix", func(c *Connection) { c.PathPrefixes = []string{"/../etc"} }, "pathPrefix"},
		{"query in prefix", func(c *Connection) { c.PathPrefixes = []string{"/v1?x=1"} }, "pathPrefix"},
		{"fragment in prefix", func(c *Connection) { c.PathPrefixes = []string{"/v1#f"} }, "pathPrefix"},
		{"backslash in prefix", func(c *Connection) { c.PathPrefixes = []string{`/v1\..`} }, "pathPrefix"},
		{"no methods", func(c *Connection) { c.Methods = nil }, "method"},
		{"empty method", func(c *Connection) { c.Methods = []string{""} }, "method"},
		{"method with space", func(c *Connection) { c.Methods = []string{"G ET"} }, "method"},
		{"bad cidr", func(c *Connection) { c.AllowedCIDRs = []string{"not-a-cidr"} }, "CIDR"},
		{"empty cidr", func(c *Connection) { c.AllowedCIDRs = []string{"   "} }, "CIDR"},
		{"negative maxBytes", func(c *Connection) { c.MaxBytes = -1 }, "maxBytes"},
		{"oversized maxBytes", func(c *Connection) { c.MaxBytes = 1 << 30 }, "maxBytes"},
		{"negative timeoutMs", func(c *Connection) { c.TimeoutMs = -1 }, "timeoutMs"},
		{"oversized timeoutMs", func(c *Connection) { c.TimeoutMs = 60001 }, "timeoutMs"},
		{"bad secret name", func(c *Connection) { c.SecretName = "Bad Name" }, "secretName"},
		{"secret without inject header", func(c *Connection) {
			c.SecretName = "api.token"
			c.Inject = Inject{Format: "Bearer {secret}"}
		}, "inject.header"},
		{"secret with invalid inject header", func(c *Connection) {
			c.SecretName = "api.token"
			c.Inject = Inject{Header: "Bad Header", Format: "Bearer {secret}"}
		}, "inject.header"},
		{"secret without placeholder", func(c *Connection) {
			c.SecretName = "api.token"
			c.Inject = Inject{Header: "Authorization", Format: "Bearer "}
		}, "{secret}"},
		{"inject without secret", func(c *Connection) {
			c.Inject = Inject{Header: "Authorization", Format: "Bearer {secret}"}
		}, "requires a secretName"},
		{"inject format only", func(c *Connection) { c.Inject = Inject{Format: "Bearer {secret}"} }, "requires a secretName"},
	} {
		c := cov2Conn("policy")
		tc.patch(&c)
		_, err := reg.Upsert(ctx, c)
		if err == nil {
			t.Fatalf("%s: Upsert accepted an abusive policy", tc.name)
		}
		if errCode(err) != httpx.CodeInvalidArgument {
			t.Fatalf("%s: Upsert = %v, want INVALID_ARGUMENT", tc.name, err)
		}
		if !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: error = %v, want it to mention %q", tc.name, err, tc.want)
		}
	}
	// Nothing from the rejection table reached the database.
	items, err := reg.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 0 {
		t.Fatalf("rejected connections were stored: %+v", items)
	}
}

// TestCov2UpsertStoresEmptyAppGrantList pins that "granted to nobody" is stored as an empty array,
// not a NULL, so ForApp can never see a corrupt row.
func TestCov2UpsertStoresEmptyAppGrantList(t *testing.T) {
	reg := NewRegistry(testutil.DB(t), testutil.NewClock().Now)
	ctx := context.Background()
	c := cov2Conn("nogrant")
	c.AppIDs = nil
	c.AllowedCIDRs = nil
	saved, err := reg.Upsert(ctx, c)
	if err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	if saved.AppIDs == nil || len(saved.AppIDs) != 0 {
		t.Fatalf("AppIDs = %#v, want an empty slice", saved.AppIDs)
	}
	if saved.SecretName != "" {
		t.Fatalf("SecretName = %q, want the empty secret stored as NULL", saved.SecretName)
	}
	var secret sql.NullString
	if err := reg.db.QueryRow(`SELECT secret_name FROM connections WHERE alias = 'nogrant'`).Scan(&secret); err != nil {
		t.Fatal(err)
	}
	if secret.Valid {
		t.Fatalf("secret_name = %#v, want NULL for a connection without a secret", secret)
	}
	aliases, err := reg.ForApp(ctx, "app-1")
	if err != nil {
		t.Fatalf("ForApp: %v", err)
	}
	if len(aliases) != 0 {
		t.Fatalf("ForApp = %+v, want no aliases for an ungranted connection", aliases)
	}
}

// TestCov2UpsertMapsSaveFailureToConflict pins that a failed write is a CONFLICT naming the alias
// and that no partial row is left behind for an operator to misread as a saved policy.
func TestCov2UpsertMapsSaveFailureToConflict(t *testing.T) {
	db := testutil.DB(t)
	reg := NewRegistry(db, testutil.NewClock().Now)
	ctx := context.Background()
	if _, err := reg.Upsert(ctx, cov2Conn("first")); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TRIGGER cov2_block_insert BEFORE INSERT ON connections
		BEGIN SELECT RAISE(ABORT, 'cov2 insert blocked'); END`); err != nil {
		t.Fatal(err)
	}
	_, err := reg.Upsert(ctx, cov2Conn("blocked"))
	if errCode(err) != httpx.CodeConflict {
		t.Fatalf("Upsert with a blocked insert = %v, want CONFLICT", err)
	}
	if !strings.Contains(err.Error(), `"blocked"`) {
		t.Fatalf("error = %v, want it to name the alias", err)
	}
	if _, err := reg.Get(ctx, "blocked"); errCode(err) != httpx.CodeNotFound {
		t.Fatalf("Get after a failed save = %v, want NOT_FOUND", err)
	}
	// An update of an existing row is blocked the same way and leaves the old policy in force.
	if _, err := db.Exec(`CREATE TRIGGER cov2_block_update BEFORE UPDATE ON connections
		BEGIN SELECT RAISE(ABORT, 'cov2 update blocked'); END`); err != nil {
		t.Fatal(err)
	}
	c := cov2Conn("first")
	c.Origin = "https://moved.example.com"
	if _, err := reg.Upsert(ctx, c); errCode(err) != httpx.CodeConflict {
		t.Fatalf("Upsert(update) with a blocked write = %v, want CONFLICT", err)
	}
	before, err := reg.Get(ctx, "first")
	if err != nil {
		t.Fatal(err)
	}
	if before.Origin != "https://api.example.com" {
		t.Fatalf("origin changed to %q despite the failed save", before.Origin)
	}
	for _, trg := range []string{"cov2_block_insert", "cov2_block_update"} {
		if _, err := db.Exec(`DROP TRIGGER ` + trg); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := reg.Upsert(ctx, c); err != nil {
		t.Fatalf("Upsert after removing the triggers: %v", err)
	}
}

// TestCov2RegistryFailuresNeverLookLikeNotFound pins that a broken database is reported as a
// failure of the service, never silently as "no such connection" (which an app would read as a
// policy removal) and never as a panic.
func TestCov2RegistryFailuresNeverLookLikeNotFound(t *testing.T) {
	db := testutil.DB(t)
	reg := NewRegistry(db, testutil.NewClock().Now)
	ctx := context.Background()
	if _, err := reg.Upsert(ctx, cov2Conn("gone")); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DROP TABLE connections`); err != nil {
		t.Fatal(err)
	}
	_, err := reg.Upsert(ctx, cov2Conn("again"))
	if errCode(err) != httpx.CodeInternal {
		t.Fatalf("Upsert without the table = %v, want INTERNAL", err)
	}
	if !strings.Contains(err.Error(), "lookup") {
		t.Fatalf("error = %v, want the lookup diagnosis", err)
	}
	if _, err := reg.List(ctx); errCode(err) != httpx.CodeInternal {
		t.Fatalf("List without the table = %v, want INTERNAL", err)
	}
	// RR35-008: Delete keeps the driver cause and lets httpx decide, so the check is the rendered
	// verdict plus a cause that names the real failure rather than a not-found diagnosis.
	delErr := reg.Delete(ctx, "gone")
	if renderedCode(t, delErr) != httpx.CodeInternal {
		t.Fatalf("Delete without the table = %v, want INTERNAL", delErr)
	}
	if !strings.Contains(delErr.Error(), "no such table") {
		t.Fatalf("Delete error = %v, want the driver cause to survive", delErr)
	}
	if strings.Contains(delErr.Error(), "not found") {
		t.Fatalf("Delete error = %v, must not claim NOT_FOUND", delErr)
	}
	if _, err := reg.ForApp(ctx, "app-1"); err == nil {
		t.Fatal("ForApp without the table succeeded")
	} else if strings.Contains(err.Error(), "not found") {
		t.Fatalf("ForApp error = %v, must not claim NOT_FOUND", err)
	}
	if _, err := reg.Get(ctx, "gone"); err == nil {
		t.Fatal("Get without the table succeeded")
	} else if errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("Get leaked the raw sql.ErrNoRows sentinel: %v", err)
	}
}

// TestCov2GetAndListRejectCorruptRows pins the anti-pattern defence for every JSON/timestamp column:
// a corrupt row is an INTERNAL error, never a half-parsed connection whose policy silently widened.
func TestCov2GetAndListRejectCorruptRows(t *testing.T) {
	for _, tc := range []struct {
		column, value, want string
	}{
		{"path_prefixes", `{"not":"an array"}`, "path_prefixes"},
		{"methods", `["GET"`, "methods"},
		{"inject", `not json`, "inject"},
		{"allowed_cidrs", `12`, "allowed_cidrs"},
		{"app_ids", `{"a":1}`, "app_ids"},
		{"created_at", `01/02/2026`, "created_at"},
		{"updated_at", `not-a-time`, "updated_at"},
	} {
		t.Run(tc.column, func(t *testing.T) {
			db := testutil.DB(t)
			reg := NewRegistry(db, testutil.NewClock().Now)
			ctx := context.Background()
			cols := map[string]string{tc.column: tc.value}
			if tc.column != "created_at" {
				cols["created_at"] = "2026-01-01T00:00:00.5Z" // exercises the RFC3339Nano layout too
			}
			cov2RawRow(t, db, cols)
			_, err := reg.Get(ctx, "cov2")
			if errCode(err) != httpx.CodeInternal {
				t.Fatalf("Get = %v, want INTERNAL for a corrupt row", err)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Get error = %v, want it to name %s", err, tc.want)
			}
			// The list endpoint fails the same way instead of dropping the row quietly.
			if _, err := reg.List(ctx); err == nil {
				t.Fatal("List accepted a corrupt row")
			}
			// The app-facing view is derived from List, so it must fail closed too.
			if _, err := reg.ForApp(ctx, "app-1"); err == nil {
				t.Fatal("ForApp accepted a corrupt row")
			}
		})
	}
	// A row whose type affinity cannot be honoured is a scan failure, not a corrupt-JSON one, and is
	// still surfaced rather than treated as "no such connection".
	db := testutil.DB(t)
	reg := NewRegistry(db, testutil.NewClock().Now)
	cov2RawRow(t, db, map[string]string{"app_ids": "oops"})
	if _, err := reg.Get(context.Background(), "cov2"); err == nil {
		t.Fatal("Get accepted a non-array app_ids")
	}
}

// TestCov2ParseTimeAcceptsBothLayouts pins the timestamp grammar read out of the control database.
func TestCov2ParseTimeAcceptsBothLayouts(t *testing.T) {
	for _, in := range []string{"2026-01-01T00:00:00Z", "2026-01-01T00:00:00.123456789Z"} {
		got, err := parseTime(in)
		if err != nil {
			t.Fatalf("parseTime(%q): %v", in, err)
		}
		if got.Location() != time.UTC || got.Year() != 2026 {
			t.Fatalf("parseTime(%q) = %v, want UTC 2026", in, got)
		}
	}
	for _, in := range []string{"", "2026-01-01", "2026-01-01T00:00:00", "not-a-time"} {
		if _, err := parseTime(in); err == nil {
			t.Fatalf("parseTime(%q) succeeded, want an error", in)
		}
	}
}

// TestCov2DeleteMapsMissingRowToNotFound pins DELETE on an unknown alias: NOT_FOUND, and a real
// delete still reports success exactly once.
func TestCov2DeleteMapsMissingRowToNotFound(t *testing.T) {
	db := testutil.DB(t)
	reg := NewRegistry(db, testutil.NewClock().Now)
	ctx := context.Background()
	if err := reg.Delete(ctx, "absent"); errCode(err) != httpx.CodeNotFound {
		t.Fatalf("Delete(absent) = %v, want NOT_FOUND", err)
	}
	if _, err := reg.Upsert(ctx, cov2Conn("bye")); err != nil {
		t.Fatal(err)
	}
	if err := reg.Delete(ctx, "bye"); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if err := reg.Delete(ctx, "bye"); errCode(err) != httpx.CodeNotFound {
		t.Fatalf("second Delete = %v, want NOT_FOUND", err)
	}
}
