// Package connections implements the connection registry and the SSRF-safe request broker (SEC-02).
// Apps never perform network requests themselves; they address a registered alias and the broker
// enforces origin, path prefix, method, header, secret-injection, size and time policy.
package connections

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/dbirks/smush/internal/audit"
	"github.com/dbirks/smush/internal/httpx"
)

// Inject describes how the resolved vault secret is attached to the upstream request. Format must
// contain the literal placeholder {secret}; it is the whole header value, e.g. "Bearer {secret}".
type Inject struct {
	Header string `json:"header,omitempty"`
	Format string `json:"format,omitempty"`
}

// Connection is one approved outbound endpoint plus its policy.
type Connection struct {
	ID           string   `json:"id"`
	Alias        string   `json:"alias"`
	Origin       string   `json:"origin"` // normalised scheme://host[:port], https|http only
	PathPrefixes []string `json:"pathPrefixes"`
	Methods      []string `json:"methods"`
	SecretName   string   `json:"secretName,omitempty"`
	Inject       Inject   `json:"inject"`
	AllowPrivate bool     `json:"allowPrivate"`
	AllowedCIDRs []string `json:"allowedCidrs"`
	MaxBytes     int64    `json:"maxBytes"`
	TimeoutMs    int      `json:"timeoutMs"`
	AppIDs       []string `json:"appIds"`

	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// SafeAlias is what an app may learn about a grant: never the origin, never the secret name.
type SafeAlias struct {
	Alias        string   `json:"alias"`
	Methods      []string `json:"methods"`
	PathPrefixes []string `json:"pathPrefixes"`
}

const (
	defaultMaxBytes  = 1 << 20
	defaultTimeoutMs = 10_000
	maxAliasLen      = 64
)

var aliasRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,63}$`)

// Registry stores connections in the control database (table connections, owned by this package).
type Registry struct {
	db  *sql.DB
	now func() time.Time
}

// NewRegistry returns a registry backed by db.
func NewRegistry(db *sql.DB, now func() time.Time) *Registry {
	if now == nil {
		now = time.Now
	}
	return &Registry{db: db, now: now}
}

// NormaliseOrigin lower-cases scheme/host, drops a default port, and rejects anything but an
// http/https authority: no userinfo, path, query, fragment, IP zone, or non-canonical host.
func NormaliseOrigin(raw string) (string, error) {
	if raw == "" {
		return "", httpx.Errorf(httpx.CodeInvalidArgument, "connection origin is required")
	}
	if strings.ContainsAny(raw, " \t\r\n\\") {
		return "", httpx.Errorf(httpx.CodeInvalidArgument, "connection origin contains forbidden characters")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", httpx.Errorf(httpx.CodeInvalidArgument, "connection origin is not a valid URL: %v", err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", httpx.Errorf(httpx.CodeInvalidArgument, "connection origin scheme must be http or https")
	}
	if u.User != nil {
		return "", httpx.Errorf(httpx.CodeInvalidArgument, "connection origin must not contain userinfo")
	}
	if (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return "", httpx.Errorf(httpx.CodeInvalidArgument, "connection origin must be scheme://host[:port] only (no path, query or fragment)")
	}
	host := u.Hostname()
	if host == "" {
		return "", httpx.Errorf(httpx.CodeInvalidArgument, "connection origin has no host")
	}
	host = strings.ToLower(host)
	if strings.Contains(host, "%") { // IPv6 zone id: never acceptable in a registered origin
		return "", httpx.Errorf(httpx.CodeInvalidArgument, "connection origin IPv6 host must not carry a zone id")
	}
	if p := u.Port(); p != "" {
		if !allDigits(p) {
			return "", httpx.Errorf(httpx.CodeInvalidArgument, "connection origin port %q is not valid", p)
		}
		if !isDefaultPort(scheme, p) {
			host = net.JoinHostPort(host, p)
		} else if strings.Contains(host, ":") { // default port dropped: the IPv6 literal still needs its brackets
			host = "[" + host + "]"
		}
	} else if strings.Contains(host, ":") { // bare IPv6 literal needs its brackets back
		host = "[" + host + "]"
	}
	return scheme + "://" + host, nil
}

func isDefaultPort(scheme, port string) bool {
	if !allDigits(port) {
		return false
	}
	switch port {
	case "80":
		return scheme == "http"
	case "443":
		return scheme == "https"
	}
	return false
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// validate checks the policy fields of a connection and applies defaults.
func (c *Connection) validate() error {
	if !aliasRe.MatchString(c.Alias) {
		return httpx.Errorf(httpx.CodeInvalidArgument, "connection alias must match %s", aliasRe.String())
	}
	if len(c.Alias) > maxAliasLen {
		return httpx.Errorf(httpx.CodeInvalidArgument, "connection alias is too long")
	}
	if len(c.PathPrefixes) == 0 {
		return httpx.Errorf(httpx.CodeInvalidArgument, "connection must declare at least one pathPrefix")
	}
	for _, p := range c.PathPrefixes {
		if !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") || strings.Contains(p, "..") || strings.ContainsAny(p, "\\\\?#") {
			return httpx.Errorf(httpx.CodeInvalidArgument, "invalid pathPrefix %q", p)
		}
	}
	if len(c.Methods) == 0 {
		return httpx.Errorf(httpx.CodeInvalidArgument, "connection must declare at least one method")
	}
	for _, m := range c.Methods {
		if !validMethod(m) {
			return httpx.Errorf(httpx.CodeInvalidArgument, "invalid method %q", m)
		}
	}
	for _, cidr := range c.AllowedCIDRs {
		if _, err := parsePrefix(cidr); err != nil {
			return err
		}
	}
	if c.MaxBytes < 0 || c.MaxBytes > defaultMaxBytes {
		return httpx.Errorf(httpx.CodeInvalidArgument, "maxBytes must be between 1 and %d", int64(defaultMaxBytes))
	}
	if c.TimeoutMs < 0 || c.TimeoutMs > 60_000 {
		return httpx.Errorf(httpx.CodeInvalidArgument, "timeoutMs must be between 1 and 60000")
	}
	if c.SecretName != "" {
		if !secretNameRe.MatchString(c.SecretName) {
			return httpx.Errorf(httpx.CodeInvalidArgument, "invalid secretName")
		}
		if !validHeaderName(c.Inject.Header) {
			return httpx.Errorf(httpx.CodeInvalidArgument, "inject.header is required and must be a valid header name when a secretName is set")
		}
		if !strings.Contains(c.Inject.Format, "{secret}") {
			return httpx.Errorf(httpx.CodeInvalidArgument, "inject.format must contain {secret}")
		}
	} else if c.Inject.Header != "" || c.Inject.Format != "" {
		return httpx.Errorf(httpx.CodeInvalidArgument, "inject requires a secretName")
	}
	return nil
}

func (c *Connection) applyDefaults() {
	if c.MaxBytes == 0 {
		c.MaxBytes = defaultMaxBytes
	}
	if c.TimeoutMs == 0 {
		c.TimeoutMs = defaultTimeoutMs
	}
	if c.PathPrefixes == nil {
		c.PathPrefixes = []string{}
	}
	if c.Methods == nil {
		c.Methods = []string{}
	}
	if c.AllowedCIDRs == nil {
		c.AllowedCIDRs = []string{}
	}
	if c.AppIDs == nil {
		c.AppIDs = []string{}
	}
}

// Upsert inserts or replaces the connection identified by its alias.
func (r *Registry) Upsert(ctx context.Context, c Connection) (*Connection, error) {
	origin, err := NormaliseOrigin(c.Origin)
	if err != nil {
		return nil, err
	}
	c.Origin = origin
	if err := c.validate(); err != nil {
		return nil, err
	}
	c.applyDefaults()
	for i, m := range c.Methods {
		c.Methods[i] = strings.ToUpper(m)
	}

	var existingID string
	var createdAt string
	err = r.db.QueryRowContext(ctx, `SELECT id, created_at FROM connections WHERE alias = ?`, c.Alias).
		Scan(&existingID, &createdAt)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, httpx.Errorf(httpx.CodeInternal, "connections: lookup failed")
	}
	created, err := parseTime(createdAt)
	if err != nil {
		created = r.now().UTC()
	}
	// `existed` is captured before the create path fills a fresh id, so the audit event can say
	// whether this upsert created or replaced the entry.
	existed := existingID != ""
	if existingID == "" {
		v7, err := uuid.NewV7()
		if err != nil {
			return nil, httpx.Errorf(httpx.CodeInternal, "connections: id generation failed")
		}
		existingID = v7.String()
	}
	c.ID, c.CreatedAt, c.UpdatedAt = existingID, created, r.now().UTC()

	prefixes, _ := json.Marshal(c.PathPrefixes)
	methods, _ := json.Marshal(c.Methods)
	cidrs, _ := json.Marshal(c.AllowedCIDRs)
	appIDs, _ := json.Marshal(c.AppIDs)
	inject, _ := json.Marshal(c.Inject)
	var secret any
	if c.SecretName != "" {
		secret = c.SecretName
	}
	_, err = r.db.ExecContext(ctx,
		`INSERT INTO connections (id, alias, origin, path_prefixes, methods, secret_name, inject, allow_private,
		   allowed_cidrs, max_bytes, timeout_ms, app_ids, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(alias) DO UPDATE SET
		   origin = excluded.origin, path_prefixes = excluded.path_prefixes, methods = excluded.methods,
		   secret_name = excluded.secret_name, inject = excluded.inject, allow_private = excluded.allow_private,
		   allowed_cidrs = excluded.allowed_cidrs, max_bytes = excluded.max_bytes, timeout_ms = excluded.timeout_ms,
		   app_ids = excluded.app_ids, updated_at = excluded.updated_at`,
		c.ID, c.Alias, c.Origin, string(prefixes), string(methods), secret, string(inject), boolInt(c.AllowPrivate),
		string(cidrs), c.MaxBytes, c.TimeoutMs, string(appIDs),
		c.CreatedAt.Format(dbTimeLayout), c.UpdatedAt.Format(dbTimeLayout))
	if err != nil {
		return nil, httpx.Errorf(httpx.CodeConflict, "connections: could not save %q", c.Alias)
	}
	// An outbound-connection grant is an administrative change: journal it (metadata only — the
	// referenced secret NAME is not a value, but no value or injection material is ever stored).
	if e := audit.Admin(ctx, r.db, r.now, "connection.upsert", c.Alias, audit.OK, map[string]any{
		"alias": c.Alias, "origin": c.Origin, "methods": c.Methods, "appIds": c.AppIDs,
		"allowPrivate": c.AllowPrivate, "updated": existed,
	}); e != nil {
		return nil, e
	}
	return &c, nil
}

// Get returns the connection stored under alias.
func (r *Registry) Get(ctx context.Context, alias string) (*Connection, error) {
	row := r.db.QueryRowContext(ctx, connectionsSelect+` WHERE alias = ?`, alias)
	c, err := scanConnection(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, httpx.Errorf(httpx.CodeNotFound, "connection %q not found", alias)
	}
	if err != nil {
		return nil, err
	}
	return c, nil
}

// List returns every connection ordered by alias.
func (r *Registry) List(ctx context.Context) ([]Connection, error) {
	rows, err := r.db.QueryContext(ctx, connectionsSelect+` ORDER BY alias`)
	if err != nil {
		return nil, httpx.Errorf(httpx.CodeInternal, "connections: list failed")
	}
	defer rows.Close()
	out := []Connection{}
	for rows.Next() {
		c, err := scanConnection(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *c)
	}
	return out, rows.Err()
}

// dbErr wraps a storage failure so the driver's cause survives into the error log (see
// httpx.WriteError) and so httpx.IsRetryableDBError can still see the lock case: a busy/locked
// driver error then answers 503 UNAVAILABLE + retryable instead of the non-retryable INTERNAL an
// inline Errorf(CodeInternal, …) fixes it to, since that discards err. Nothing else classifies
// here — store.MapError runs only inside internal/store, which this package does not import, so
// every other driver failure (constraints and the like) reaches the renderer as a plain error and
// answers 500 INTERNAL. Same shape as internal/auth/auth.go's errInternal (RR35-008).
func dbErr(op string, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("connections: %s: %w", op, err)
}

// Delete removes the connection stored under alias.
func (r *Registry) Delete(ctx context.Context, alias string) error {
	res, err := r.db.ExecContext(ctx, `DELETE FROM connections WHERE alias = ?`, alias)
	if err != nil {
		return dbErr("delete", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return dbErr("delete row count", err)
	}
	if n == 0 {
		return httpx.Errorf(httpx.CodeNotFound, "connection %q not found", alias)
	}
	if e := audit.Admin(ctx, r.db, r.now, "connection.delete", alias, audit.OK, map[string]any{"alias": alias}); e != nil {
		return e
	}
	return nil
}

// ForApp returns the aliases granted to appID, reduced to what the app is allowed to know: it must
// not learn origins, secret names or injection rules (SEC-01/SEC-02).
func (r *Registry) ForApp(ctx context.Context, appID string) ([]SafeAlias, error) {
	all, err := r.List(ctx)
	if err != nil {
		return nil, err
	}
	out := []SafeAlias{}
	for _, c := range all {
		if !containsString(c.AppIDs, appID) {
			continue
		}
		out = append(out, SafeAlias{Alias: c.Alias, Methods: c.Methods, PathPrefixes: c.PathPrefixes})
	}
	return out, nil
}

const connectionsSelect = `SELECT id, alias, origin, path_prefixes, methods, secret_name, inject, allow_private,
	allowed_cidrs, max_bytes, timeout_ms, app_ids, created_at, updated_at FROM connections`

type scanner interface{ Scan(dest ...any) error }

func scanConnection(s scanner) (*Connection, error) {
	var (
		c                                        Connection
		prefixes, methods, inject, cidrs, appIDs string
		secret                                   sql.NullString
		allowPrivate                             int
		created, updated                         string
	)
	if err := s.Scan(&c.ID, &c.Alias, &c.Origin, &prefixes, &methods, &secret, &inject, &allowPrivate,
		&cidrs, &c.MaxBytes, &c.TimeoutMs, &appIDs, &created, &updated); err != nil {
		return nil, err
	}
	c.AllowPrivate = allowPrivate != 0
	c.SecretName = secret.String
	if err := json.Unmarshal([]byte(prefixes), &c.PathPrefixes); err != nil {
		return nil, httpx.Errorf(httpx.CodeInternal, "connections: corrupt path_prefixes")
	}
	if err := json.Unmarshal([]byte(methods), &c.Methods); err != nil {
		return nil, httpx.Errorf(httpx.CodeInternal, "connections: corrupt methods")
	}
	if err := json.Unmarshal([]byte(inject), &c.Inject); err != nil {
		return nil, httpx.Errorf(httpx.CodeInternal, "connections: corrupt inject")
	}
	if err := json.Unmarshal([]byte(cidrs), &c.AllowedCIDRs); err != nil {
		return nil, httpx.Errorf(httpx.CodeInternal, "connections: corrupt allowed_cidrs")
	}
	if err := json.Unmarshal([]byte(appIDs), &c.AppIDs); err != nil {
		return nil, httpx.Errorf(httpx.CodeInternal, "connections: corrupt app_ids")
	}
	var err error
	if c.CreatedAt, err = parseTime(created); err != nil {
		return nil, httpx.Errorf(httpx.CodeInternal, "connections: corrupt created_at")
	}
	if c.UpdatedAt, err = parseTime(updated); err != nil {
		return nil, httpx.Errorf(httpx.CodeInternal, "connections: corrupt updated_at")
	}
	return &c, nil
}

func parseTime(s string) (time.Time, error) {
	for _, layout := range []string{time.RFC3339Nano, dbTimeLayout} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("invalid timestamp %q", s)
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func containsString(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
