package providers

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/dbirks/smush/internal/audit"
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

// checkSecretTransport is the M1-R-017 policy: a provider that carries a Vault secret must be
// reached over https, because the request would otherwise put the credential on the wire in
// cleartext. Plain http is accepted only when the operator explicitly opted into private networks
// (options.allowPrivate) AND the host is provably loopback or on a private network. Anything else
// — including hostnames that cannot be classified without resolving them — is refused; use https
// or an IP literal in 127.0.0.0/8, ::1, RFC1918 or fc00::/7. The caller chooses the problem code:
// registration reports INVALID_ARGUMENT, a request-time refusal reports DENIED.
func checkSecretTransport(baseURL, secretName string, opts map[string]any, code string) error {
	if secretName == "" {
		return nil
	}
	u, e := url.Parse(strings.TrimSpace(baseURL))
	if e != nil || u.Scheme != "http" {
		return nil // no scheme at all, or https: nothing to refuse here (normalizeBaseURL checks syntax)
	}
	if allow, _ := opts["allowPrivate"].(bool); !allow {
		return httpx.Errorf(code, "provider base URL must use https when a secret is configured (set options.allowPrivate for a loopback or private endpoint)")
	}
	if !privateHost(u.Hostname()) {
		return httpx.Errorf(code, "provider base URL host %q is not a loopback or private address; use https", u.Hostname())
	}
	return nil
}

// privateHost reports whether host is provably loopback or private without any name resolution:
// "localhost", or an IP literal in 127.0.0.0/8, ::1, RFC1918/ULA private space. Link-local,
// CGNAT, metadata, multicast and unspecified addresses are never private enough, and a plain
// hostname is refused because its address is unknown until it is resolved.
func privateHost(host string) bool {
	if host == "" {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip, e := netip.ParseAddr(host)
	if e != nil {
		return false
	}
	ip = ip.Unmap()
	if ip.Zone() != "" {
		ip = ip.WithZone("")
	}
	if ip.IsUnspecified() || ip.IsMulticast() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
		return false
	}
	return ip.IsLoopback() || ip.IsPrivate()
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
		if e = checkSecretTransport(p.BaseURL, p.SecretName, p.Options, httpx.CodeInvalidArgument); e != nil {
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
	if e != nil {
		return e
	}
	// Administrative change (spec: audit administrative changes). Metadata only: no option value
	// and no secret name reach the trail — an options map can carry anything a caller typed.
	if e := audit.Admin(ctx, r.db, r.now, "provider.upsert", p.Alias, audit.OK, map[string]any{
		"alias": p.Alias, "kind": p.Kind, "driver": p.Driver, "model": p.Model,
	}); e != nil {
		return e
	}
	return nil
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
	if e == nil {
		if e := audit.Admin(ctx, r.db, r.now, "provider.delete", alias, audit.OK, map[string]any{"alias": alias}); e != nil {
			return e
		}
	}
	return e
}
