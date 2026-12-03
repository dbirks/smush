package registry

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/testutil"
)

func newService(t *testing.T) (*Service, *sql.DB, *testutil.Clock) {
	t.Helper()
	db := testutil.DB(t)
	clk := testutil.NewClock()
	return New(db, clk.Now), db, clk
}

func TestCreateAssignsIdentity(t *testing.T) {
	svc, _, clk := newService(t)
	ctx := context.Background()

	app, err := svc.Create(ctx, "com.example.idea-inbox", "Idea Inbox", "", false)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if app.ID == "" || !strings.Contains(app.ID, "-") {
		t.Errorf("id = %q, want a uuid", app.ID)
	}
	if app.AppKey != "com.example.idea-inbox" || app.DisplayName != "Idea Inbox" {
		t.Errorf("identity = %+v", app)
	}
	if app.Slug != "idea-inbox" {
		t.Errorf("slug = %q, want idea-inbox", app.Slug)
	}
	if app.Status != StatusActive || app.IsLauncher || app.ProjectPath != "" {
		t.Errorf("defaults = %+v", app)
	}
	if app.LatestGeneration != nil {
		t.Errorf("latestGeneration = %d, want nil for a brand-new app", *app.LatestGeneration)
	}
	if !app.CreatedAt.Equal(clk.Now()) || !app.UpdatedAt.Equal(clk.Now()) {
		t.Errorf("times = %v/%v, want %v", app.CreatedAt, app.UpdatedAt, clk.Now())
	}
}

func TestCreateSlugUniqueness(t *testing.T) {
	svc, _, _ := newService(t)
	ctx := context.Background()

	first, err := svc.Create(ctx, "com.example.notes", "First notes", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if first.Slug != "notes" {
		t.Fatalf("slug = %q", first.Slug)
	}
	// A different app key whose last segment collides gets -2, then -3.
	for i, key := range []string{"io.other.notes", "dev.third.notes"} {
		app, err := svc.Create(ctx, key, "Notes "+key, "", false)
		if err != nil {
			t.Fatalf("Create %s: %v", key, err)
		}
		if want := "notes-" + strconv.Itoa(i+2); app.Slug != want {
			t.Errorf("slug = %q, want %q", app.Slug, want)
		}
	}
	// An unrelated key keeps its own slug.
	other, err := svc.Create(ctx, "com.example.timer", "Timer", "", true)
	if err != nil {
		t.Fatal(err)
	}
	if other.Slug != "timer" || !other.IsLauncher {
		t.Errorf("other = %+v", other)
	}
}

func TestCreateRejectsBadInput(t *testing.T) {
	svc, _, _ := newService(t)
	ctx := context.Background()

	cases := []struct {
		name, key, appName, path string
	}{
		{"empty key", "", "x", ""},
		{"no dot", "notes", "x", ""},
		{"uppercase", "com.Example.Notes", "x", ""},
		{"space", "com.example.no tes", "x", ""},
		{"long key", "com.example." + strings.Repeat("a", 200), "x", ""},
		{"empty name", "com.example.ok", "  ", ""},
		{"long name", "com.example.ok", strings.Repeat("n", 100), ""},
	}
	for _, tc := range cases {
		_, err := svc.Create(ctx, tc.key, tc.appName, tc.path, false)
		if err == nil {
			t.Fatalf("%s: Create succeeded", tc.name)
		}
		if code := problemCode(err); code != httpx.CodeInvalidArgument {
			t.Errorf("%s: code = %s, want INVALID_ARGUMENT (%v)", tc.name, code, err)
		}
	}

	// projectPath must be absolute and exist, because a build will trust it.
	_, err := svc.Create(ctx, "com.example.pathed", "Pathed", "relative/dir", false)
	mustField(t, err, "projectPath")
	_, err = svc.Create(ctx, "com.example.pathed", "Pathed", "/definitely/not/here", false)
	mustField(t, err, "projectPath")

	dir := t.TempDir()
	app, err := svc.Create(ctx, "com.example.pathed", "Pathed", dir, false)
	if err != nil {
		t.Fatalf("Create with a real projectPath: %v", err)
	}
	if app.ProjectPath != dir {
		t.Errorf("projectPath = %q, want %q", app.ProjectPath, dir)
	}

	// A file is not a directory.
	file := filepath.Join(t.TempDir(), "smush.toml")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Create(ctx, "com.example.filed", "Filed", file, false); err == nil {
		t.Error("Create accepted a file as projectPath")
	}
}

func TestCreateDuplicateKeyConflicts(t *testing.T) {
	svc, _, _ := newService(t)
	ctx := context.Background()
	if _, err := svc.Create(ctx, "com.example.dup", "Dup", "", false); err != nil {
		t.Fatal(err)
	}
	_, err := svc.Create(ctx, "com.example.dup", "Other", "", false)
	if code := problemCode(err); code != httpx.CodeConflict {
		t.Fatalf("duplicate Create code = %s, want CONFLICT (%v)", code, err)
	}
}

func TestEnsureByKeyCreatesAndReuses(t *testing.T) {
	svc, db, _ := newService(t)
	ctx := context.Background()

	app, err := svc.EnsureByKey(ctx, "com.example.newapp", "New app", false)
	if err != nil {
		t.Fatalf("EnsureByKey create: %v", err)
	}
	if app.DisplayName != "New app" || app.Slug != "newapp" {
		t.Errorf("created = %+v", app)
	}
	again, err := svc.EnsureByKey(ctx, "com.example.newapp", "Renamed", true)
	if err != nil {
		t.Fatalf("EnsureByKey reuse: %v", err)
	}
	if again.ID != app.ID {
		t.Errorf("EnsureByKey created a second row: %s vs %s", again.ID, app.ID)
	}
	if again.DisplayName != "New app" {
		t.Errorf("EnsureByKey must not rename an existing app, got %q", again.DisplayName)
	}
	// An empty name still yields a usable display name.
	n, err := svc.EnsureByKey(ctx, "com.example.bare", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if n.DisplayName != "bare" {
		t.Errorf("display name = %q, want the fallback", n.DisplayName)
	}
	var nRows int
	if err := db.QueryRow(`SELECT count(*) FROM apps`).Scan(&nRows); err != nil {
		t.Fatal(err)
	}
	if nRows != 2 {
		t.Errorf("apps rows = %d, want 2", nRows)
	}
	if _, err := svc.EnsureByKey(ctx, "not-reverse-dns", "x", false); problemCode(err) != httpx.CodeInvalidArgument {
		t.Errorf("bad key: code = %s (%v)", problemCode(err), err)
	}
}

func TestGetByKeyIDAndSlug(t *testing.T) {
	svc, _, _ := newService(t)
	ctx := context.Background()
	app, err := svc.Create(ctx, "com.example.lookup", "Lookup", "", false)
	if err != nil {
		t.Fatal(err)
	}
	for _, ref := range []string{app.ID, app.AppKey, app.Slug} {
		got, err := svc.Get(ctx, ref)
		if err != nil {
			t.Fatalf("Get(%q): %v", ref, err)
		}
		if got.ID != app.ID {
			t.Errorf("Get(%q) returned %s", ref, got.ID)
		}
	}
	if _, err := svc.Get(ctx, "no.such.app"); problemCode(err) != httpx.CodeNotFound {
		t.Errorf("missing app: code = %s", problemCode(err))
	}
	if _, err := svc.Get(ctx, ""); problemCode(err) != httpx.CodeNotFound {
		t.Errorf("empty ref: code = %s", problemCode(err))
	}
	// A long reference is bounded in the error message.
	if _, err := svc.Get(ctx, strings.Repeat("x", 300)); err == nil || len(err.Error()) > 200 {
		t.Errorf("oversized reference leaked into the error: %v", err)
	}
}

func TestListAndArchive(t *testing.T) {
	svc, _, clk := newService(t)
	ctx := context.Background()

	apps, err := svc.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(apps) != 0 {
		t.Fatalf("list on a fresh server = %+v", apps)
	}
	a, _ := svc.Create(ctx, "com.example.alpha", "Alpha", "", false)
	clk.Advance(time.Minute)
	b, _ := svc.Create(ctx, "com.example.beta", "Beta", "", true)

	apps, err = svc.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(apps) != 2 || apps[0].Slug != "alpha" || apps[1].Slug != "beta" {
		t.Fatalf("list = %+v", apps)
	}
	if apps[1].IsLauncher != true {
		t.Error("launcher flag lost")
	}

	if err := svc.Archive(ctx, a.ID); err != nil {
		t.Fatalf("Archive: %v", err)
	}
	got, err := svc.Get(ctx, a.Slug)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != StatusArchived {
		t.Errorf("status = %s, want archived", got.Status)
	}
	if !got.UpdatedAt.After(got.CreatedAt) {
		t.Errorf("archive did not bump updated_at: %+v", got)
	}
	if err := svc.Archive(ctx, a.ID); err != nil {
		t.Errorf("archiving twice must be a no-op: %v", err)
	}
	// Archived apps stay in the list and keep their history (G-03 retention).
	apps, _ = svc.List(ctx)
	if len(apps) != 2 {
		t.Errorf("archived app vanished from the list")
	}
	if err := svc.Archive(ctx, "com.example.none"); problemCode(err) != httpx.CodeNotFound {
		t.Errorf("archive unknown app: code = %s", problemCode(err))
	}
	_ = b
}

func TestLatestGenerationIsTheMax(t *testing.T) {
	svc, db, _ := newService(t)
	ctx := context.Background()
	app, err := svc.Create(ctx, "com.example.genned", "Genned", "", false)
	if err != nil {
		t.Fatal(err)
	}
	if app.LatestGeneration != nil {
		t.Fatalf("new app has generations: %v", *app.LatestGeneration)
	}
	insertKeys(t, db)
	insertGeneration(t, db, app.ID, 1)
	insertGeneration(t, db, app.ID, 4)
	got, err := svc.Get(ctx, app.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.LatestGeneration == nil || *got.LatestGeneration != 4 {
		t.Errorf("latestGeneration = %v, want 4", got.LatestGeneration)
	}
	apps, _ := svc.List(ctx)
	if len(apps) != 1 || apps[0].LatestGeneration == nil || *apps[0].LatestGeneration != 4 {
		t.Errorf("List lost latestGeneration: %+v", apps)
	}
}

func TestTimesRoundTripRFC3339(t *testing.T) {
	svc, db, clk := newService(t)
	ctx := context.Background()
	app, err := svc.Create(ctx, "com.example.times", "Times", "", false)
	if err != nil {
		t.Fatal(err)
	}
	var raw string
	if err := db.QueryRow(`SELECT created_at FROM apps WHERE id = ?`, app.ID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if _, err := time.Parse(time.RFC3339, raw); err != nil {
		t.Errorf("created_at %q is not RFC 3339: %v", raw, err)
	}
	if !strings.HasSuffix(raw, "Z") {
		t.Errorf("created_at %q is not UTC", raw)
	}
	if got := parseTime(raw); !got.Equal(clk.Now()) {
		t.Errorf("parseTime(%q) = %v, want %v", raw, got, clk.Now())
	}
	if zero := parseTime("not a time"); !zero.IsZero() {
		t.Error("parseTime must yield the zero time for garbage")
	}
}

func TestSlugOf(t *testing.T) {
	cases := map[string]string{
		"com.example.idea-inbox": "idea-inbox",
		"com.example.Idea_Inbox": "idea-inbox",
		"se.mm.sh2":              "sh2",
		"com.example.-":          "app",
		"com.example.a.b":        "b",
	}
	for in, want := range cases {
		if got := slugOf(in); got != want {
			t.Errorf("slugOf(%q) = %q, want %q", in, got, want)
		}
	}
}

// insertKeys satisfies generations.key_id's foreign key. internal/releases owns
// the signing_keys table and is exercised in its own package.
func insertKeys(t *testing.T, db *sql.DB) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO signing_keys (key_id, public_key, private_ref, status, created_at)
		VALUES ('key-test', 'cHVibGlj', 'keys/key-test.ed25519', 'active', '2026-01-02T03:04:05Z')`)
	if err != nil {
		t.Fatalf("signing key: %v", err)
	}
}

// insertGeneration writes a minimal generations row directly: releases.Store is
// exercised in internal/releases, and the registry only reads the aggregate.
func insertGeneration(t *testing.T, db *sql.DB, appID string, gen int64) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO generations (id, app_id, generation, manifest_json, manifest_hash,
			signature, key_id, bundle_object, created_by, pinned, created_at)
		VALUES (?, ?, ?, ?, 'sha256:manifest', 'sig', 'key-test', 'sha256:bundle', 'test', 0,
			'2026-01-02T03:04:05Z')`, "gen-"+strconv.FormatInt(gen, 10), appID, gen, `{"schemaVersion":1}`)
	if err != nil {
		t.Fatalf("generation row: %v", err)
	}
}

func problemCode(err error) string {
	var p *httpx.Problem
	if errors.As(err, &p) {
		return p.Code
	}
	return ""
}

func mustCode(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected %s error, got nil", want)
	}
	if got := problemCode(err); got != want {
		t.Fatalf("error code = %s, want %s (%v)", got, want, err)
	}
}

func mustField(t *testing.T, err error, prefix string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected an error mentioning %q", prefix)
	}
	var p *httpx.Problem
	if !errors.As(err, &p) {
		t.Fatalf("not a problem: %v", err)
	}
	field, _ := p.Details["field"].(string)
	if !strings.HasPrefix(field, prefix) {
		t.Fatalf("details field = %q, want prefix %q", field, prefix)
	}
}
