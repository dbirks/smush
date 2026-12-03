package providers

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/google/uuid"
)

type Provider struct {
	ID         string         `json:"id"`
	Alias      string         `json:"alias"`
	Kind       string         `json:"kind"`
	Driver     string         `json:"driver"`
	BaseURL    string         `json:"baseUrl,omitempty"`
	Model      string         `json:"model"`
	SecretName string         `json:"secretName,omitempty"`
	Options    map[string]any `json:"options"`
}
type Registry struct {
	db  *sql.DB
	now func() time.Time
}

func NewRegistry(db *sql.DB, now func() time.Time) *Registry {
	if now == nil {
		now = time.Now
	}
	return &Registry{db, now}
}

var aliasPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,63}$`)

func normalizeBaseURL(s string) (string, error) {
	u, e := url.Parse(strings.TrimSpace(s))
	if e != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", httpx.Errorf(httpx.CodeInvalidArgument, "invalid provider base URL")
	}
	u.Path = strings.TrimRight(u.Path, "/")
	if !strings.HasSuffix(u.Path, "/v1") {
		u.Path += "/v1"
	}
	u.RawPath = ""
	return u.String(), nil
}
func (r *Registry) Upsert(ctx context.Context, p Provider) error {
	if !aliasPattern.MatchString(p.Alias) || (p.Kind != "llm" && p.Kind != "stt") || (p.Driver != "fake" && p.Driver != "openai") || p.Model == "" || (p.SecretName != "" && !aliasPattern.MatchString(p.SecretName)) {
		return httpx.Errorf(httpx.CodeInvalidArgument, "invalid provider configuration")
	}
	if p.Driver == "openai" {
		var e error
		p.BaseURL, e = normalizeBaseURL(p.BaseURL)
		if e != nil {
			return e
		}
	}
	if p.Options == nil {
		p.Options = map[string]any{}
	}
	b, e := json.Marshal(p.Options)
	if e != nil {
		return httpx.Errorf(httpx.CodeInvalidArgument, "invalid provider options")
	}
	if p.ID == "" {
		id, e := uuid.NewV7()
		if e != nil {
			return e
		}
		p.ID = id.String()
	}
	t := r.now().UTC().Format(time.RFC3339Nano)
	_, e = r.db.ExecContext(ctx, `INSERT INTO providers(id,alias,kind,driver,base_url,model,secret_name,options,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?) ON CONFLICT(alias) DO UPDATE SET kind=excluded.kind,driver=excluded.driver,base_url=excluded.base_url,model=excluded.model,secret_name=excluded.secret_name,options=excluded.options,updated_at=excluded.updated_at`, p.ID, p.Alias, p.Kind, p.Driver, p.BaseURL, p.Model, p.SecretName, string(b), t, t)
	return e
}
func scan(row interface{ Scan(...any) error }) (Provider, error) {
	var p Provider
	var opts string
	var base, secret sql.NullString
	e := row.Scan(&p.ID, &p.Alias, &p.Kind, &p.Driver, &base, &p.Model, &secret, &opts)
	if errors.Is(e, sql.ErrNoRows) {
		return p, httpx.Errorf(httpx.CodeNotFound, "provider not found")
	}
	if e != nil {
		return p, e
	}
	p.BaseURL = base.String
	p.SecretName = secret.String
	e = json.Unmarshal([]byte(opts), &p.Options)
	return p, e
}

const cols = `id,alias,kind,driver,base_url,model,secret_name,options`

func (r *Registry) Get(ctx context.Context, alias string) (Provider, error) {
	return scan(r.db.QueryRowContext(ctx, `SELECT `+cols+` FROM providers WHERE alias=?`, alias))
}
func (r *Registry) List(ctx context.Context) ([]Provider, error) {
	rows, e := r.db.QueryContext(ctx, `SELECT `+cols+` FROM providers ORDER BY alias`)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := []Provider{}
	for rows.Next() {
		p, e := scan(rows)
		if e != nil {
			return nil, e
		}
		out = append(out, p)
	}
	return out, rows.Err()
}
func (r *Registry) Delete(ctx context.Context, alias string) error {
	res, e := r.db.ExecContext(ctx, `DELETE FROM providers WHERE alias=?`, alias)
	if e != nil {
		return e
	}
	n, e := res.RowsAffected()
	if e == nil && n == 0 {
		return httpx.Errorf(httpx.CodeNotFound, "provider not found")
	}
	return e
}
