// Package registry owns the apps table: the catalogue of applications installed
// on this server (B-01 identity, A-03 reverse-DNS app id, G-01 generation
// pointer). It holds no release material — generations and deployments live in
// internal/releases and read the app row through this Service.
package registry

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/dbirks/smush/internal/audit"
	"github.com/dbirks/smush/internal/httpx"
	"github.com/google/uuid"
)

// App statuses (mirrors the apps.status CHECK constraint).
const (
	StatusActive   = "active"
	StatusArchived = "archived"
)

// MaxAppKeyBytes and MaxNameBytes bound the identity fields; they match the
// manifest schema's appId/displayName limits (protocol/schemas/manifest.v1.json).
const (
	MaxAppKeyBytes = 128
	MaxNameBytes   = 64
)

// appKeyPattern is the reverse-DNS app id form used everywhere (smush.toml id,
// manifest.appId). It is never accepted from a device actor.
var appKeyPattern = regexp.MustCompile(`^[a-z0-9]+(\.[a-z0-9-]+)+$`)

// App is one application. LatestGeneration is the highest generation ever
// created for the app (nil when it has none yet); it is the catalogue's answer
// to "what is the newest code we have", not what any device is running.
type App struct {
	ID               string    `json:"id"`
	AppKey           string    `json:"appId"`
	Slug             string    `json:"slug"`
	DisplayName      string    `json:"name"`
	ProjectPath      string    `json:"projectPath,omitempty"`
	IsLauncher       bool      `json:"isLauncher"`
	Status           string    `json:"status"`
	LatestGeneration *int64    `json:"latestGeneration"`
	CreatedAt        time.Time `json:"createdAt"`
	UpdatedAt        time.Time `json:"updatedAt"`
}

// Service reads and writes the apps table.
type Service struct {
	db  *sql.DB
	now func() time.Time
}

// New returns a Service over db, stamping timestamps from now.
func New(db *sql.DB, now func() time.Time) *Service {
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	return &Service{db: db, now: now}
}

// Create registers an app. appKey must be a reverse-DNS id, name a short display
// name. projectPath (optional, admin-provided only — never from a device actor)
// must be absolute and exist, so a typo fails at registration instead of at
// build time. The slug comes from the last segment of appKey and is made unique
// by appending -2, -3, ... A duplicate appKey is a CONFLICT.
func (s *Service) Create(ctx context.Context, appKey, name, projectPath string, launcher bool) (*App, error) {
	appKey = strings.TrimSpace(appKey)
	name = strings.TrimSpace(name)
	projectPath = strings.TrimSpace(projectPath)
	switch {
	case appKey == "":
		return nil, invalid("appId", "appId is required")
	case len(appKey) > MaxAppKeyBytes:
		return nil, invalid("appId", "appId is longer than %d bytes", MaxAppKeyBytes)
	case !appKeyPattern.MatchString(appKey):
		return nil, invalid("appId", "appId %q must be a reverse-DNS id such as com.example.idea-inbox", appKey)
	case name == "":
		return nil, invalid("name", "name is required")
	case len(name) > MaxNameBytes:
		return nil, invalid("name", "name is longer than %d bytes", MaxNameBytes)
	}
	if err := checkProjectPath(projectPath); err != nil {
		return nil, err
	}

	var dup int
	err := s.db.QueryRowContext(ctx, `SELECT 1 FROM apps WHERE app_key = ?`, appKey).Scan(&dup)
	if err == nil {
		return nil, httpx.Errorf(httpx.CodeConflict, "app %s is already registered", appKey)
	} else if !errors.Is(err, sql.ErrNoRows) {
		return nil, httpx.Errorf(httpx.CodeInternal, "registry: %v", err)
	}

	slug, err := s.uniqueSlug(ctx, appKey)
	if err != nil {
		return nil, err
	}
	id, err := newID()
	if err != nil {
		return nil, err
	}
	stamp := formatTime(s.now())
	_, err = s.db.ExecContext(ctx,
		`INSERT INTO apps (id, app_key, slug, display_name, project_path, is_launcher, status, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id, appKey, slug, name, nullStr(projectPath), boolInt(launcher), StatusActive, stamp, stamp)
	if err != nil {
		if isUniqueErr(err) { // raced another Create for the same appKey
			return nil, httpx.Errorf(httpx.CodeConflict, "app %s is already registered", appKey)
		}
		return nil, httpx.Errorf(httpx.CodeInternal, "registry: create: %v", err)
	}
	// AC-audit: registering an app is an administrative change, so it is journalled with the
	// change itself (a failed audit write fails the request, like the other control-plane writers).
	if err := audit.Admin(ctx, s.db, s.now, "app.create", id, audit.OK, map[string]any{
		"appId": appKey, "slug": slug, "isLauncher": launcher,
	}); err != nil {
		return nil, err
	}
	return s.Get(ctx, id)
}

// EnsureByKey returns the app registered under appKey, creating it when the
// server has not seen that id before. It is what `smush build` and the deploy
// pipeline call so a first build registers the app as a side effect (B-04).
func (s *Service) EnsureByKey(ctx context.Context, appKey, name string, launcher bool) (*App, error) {
	appKey = strings.TrimSpace(appKey)
	if appKey == "" || !appKeyPattern.MatchString(appKey) {
		return nil, invalid("appId", "appId %q must be a reverse-DNS id such as com.example.idea-inbox", appKey)
	}
	app, err := s.Get(ctx, appKey)
	switch {
	case err == nil:
		return app, nil
	case !isNotFound(err):
		return nil, err
	}
	app, err = s.Create(ctx, appKey, nameOrFallback(name, appKey), "", launcher)
	if err != nil && isConflict(err) { // raced another creator: the row exists now
		return s.Get(ctx, appKey)
	}
	return app, err
}

// Get resolves an app by id, reverse-DNS appId or slug.
func (s *Service) Get(ctx context.Context, idOrKeyOrSlug string) (*App, error) {
	row := s.db.QueryRowContext(ctx, appSelect+` WHERE id = ? OR app_key = ? OR slug = ?`,
		idOrKeyOrSlug, idOrKeyOrSlug, idOrKeyOrSlug)
	app, err := scanApp(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, httpx.Errorf(httpx.CodeNotFound, "unknown app %q", redact(idOrKeyOrSlug))
	}
	if err != nil {
		return nil, err
	}
	return app, nil
}

// List returns every app, archived ones included, ordered by slug.
func (s *Service) List(ctx context.Context) ([]App, error) {
	rows, err := s.db.QueryContext(ctx, appSelect+` ORDER BY slug`)
	if err != nil {
		return nil, httpx.Errorf(httpx.CodeInternal, "registry: list: %v", err)
	}
	defer rows.Close()
	var out []App
	for rows.Next() {
		app, err := scanApp(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *app)
	}
	if err := rows.Err(); err != nil {
		return nil, httpx.Errorf(httpx.CodeInternal, "registry: list: %v", err)
	}
	return out, nil
}

// Archive marks an app archived. Archived apps keep their generations and
// deployment history but disappear from /device/sync, so a device can no longer
// be handed new code for them (AC-06). Archiving twice is a no-op.
func (s *Service) Archive(ctx context.Context, id string) error {
	app, err := s.Get(ctx, id)
	if err != nil {
		return err
	}
	if app.Status == StatusArchived {
		return nil
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE apps SET status = ?, updated_at = ? WHERE id = ?`,
		StatusArchived, formatTime(s.now()), app.ID); err != nil {
		return httpx.Errorf(httpx.CodeInternal, "registry: archive: %v", err)
	}
	if err := audit.Admin(ctx, s.db, s.now, "app.archive", app.ID, audit.OK, map[string]any{
		"appId": app.AppKey, "previousStatus": app.Status,
	}); err != nil {
		return err
	}
	return nil
}

// uniqueSlug derives the slug from the last segment of appKey and returns one
// that no other app holds.
func (s *Service) uniqueSlug(ctx context.Context, appKey string) (string, error) {
	base := slugOf(appKey)
	candidate := base
	for n := 2; ; n++ {
		var taken int
		err := s.db.QueryRowContext(ctx, `SELECT 1 FROM apps WHERE slug = ?`, candidate).Scan(&taken)
		if errors.Is(err, sql.ErrNoRows) {
			return candidate, nil
		}
		if err != nil {
			return "", httpx.Errorf(httpx.CodeInternal, "registry: slug lookup: %v", err)
		}
		if n > 1000 {
			return "", httpx.Errorf(httpx.CodeConflict, "cannot derive a unique slug for %s", appKey)
		}
		candidate = base + "-" + strconv.Itoa(n)
	}
}

// slugOf lowercases the last dot-separated segment of appKey and keeps only
// URL-safe characters.
func slugOf(appKey string) string {
	seg := appKey[strings.LastIndex(appKey, ".")+1:]
	var b strings.Builder
	for i := 0; i < len(seg); i++ {
		c := seg[i]
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '-':
			b.WriteByte(c)
		case c >= 'A' && c <= 'Z':
			b.WriteByte(c - 'A' + 'a')
		case c == '_' || c == '.':
			b.WriteByte('-')
		}
	}
	slug := strings.Trim(b.String(), "-")
	if slug == "" {
		return "app"
	}
	return slug
}

// checkProjectPath enforces the admin-provided source path (B-01): absolute and
// existing. An empty path is fine (the app was not built from a local project).
func checkProjectPath(p string) error {
	if p == "" {
		return nil
	}
	if !filepath.IsAbs(p) {
		return invalid("projectPath", "projectPath must be an absolute path, got %q", redact(p))
	}
	fi, err := os.Stat(p)
	if err != nil {
		return invalid("projectPath", "projectPath %q does not exist", redact(p))
	}
	if !fi.IsDir() {
		return invalid("projectPath", "projectPath %q is not a directory", redact(p))
	}
	return nil
}

const appSelect = `SELECT id, app_key, slug, display_name, COALESCE(project_path, ''), is_launcher, status,
	created_at, updated_at,
	(SELECT MAX(generation) FROM generations g WHERE g.app_id = apps.id)
	FROM apps`

type scanner interface {
	Scan(dest ...any) error
}

func scanApp(row scanner) (*App, error) {
	var (
		app     App
		laun    int
		latest  sql.NullInt64
		created string
		updated string
	)
	if err := row.Scan(&app.ID, &app.AppKey, &app.Slug, &app.DisplayName, &app.ProjectPath, &laun,
		&app.Status, &created, &updated, &latest); err != nil {
		return nil, err
	}
	app.IsLauncher = laun != 0
	if latest.Valid {
		v := latest.Int64
		app.LatestGeneration = &v
	}
	app.CreatedAt = parseTime(created)
	app.UpdatedAt = parseTime(updated)
	return &app, nil
}

func newID() (string, error) {
	u, err := uuid.NewV7()
	if err != nil {
		return "", httpx.Errorf(httpx.CodeInternal, "registry: id: %v", err)
	}
	return u.String(), nil
}

func invalid(field, format string, args ...any) *httpx.Problem {
	return &httpx.Problem{Code: httpx.CodeInvalidArgument, Message: fmt.Sprintf(format, args...),
		Details: map[string]any{"field": field}}
}

func isNotFound(err error) bool {
	p := &httpx.Problem{}
	return errors.As(err, &p) && p.Code == httpx.CodeNotFound
}

func isConflict(err error) bool {
	p := &httpx.Problem{}
	return errors.As(err, &p) && p.Code == httpx.CodeConflict
}

func isUniqueErr(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}

func nullStr(v string) any {
	if v == "" {
		return nil
	}
	return v
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func nameOrFallback(name, appKey string) string {
	if strings.TrimSpace(name) != "" {
		return name
	}
	return appKey[strings.LastIndex(appKey, ".")+1:]
}

// formatTime writes RFC 3339 UTC with nanoseconds so two creations in the same
// second still order correctly.
func formatTime(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

func parseTime(s string) time.Time {
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC()
		}
	}
	return time.Time{}
}

// redact bounds echo of untrusted identifiers.
func redact(s string) string {
	if len(s) <= 80 {
		return s
	}
	return s[:77] + "..."
}
