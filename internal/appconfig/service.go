package appconfig

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"github.com/dbirks/smush/internal/httpx"
	"github.com/google/uuid"
	"reflect"
	"sort"
	"time"
)

type Service struct {
	db  *sql.DB
	now func() time.Time
}
type Change struct {
	Path string `json:"path"`
	Old  any    `json:"old,omitempty"`
	New  any    `json:"new,omitempty"`
}
type Version struct {
	Version   int            `json:"version"`
	Values    map[string]any `json:"values"`
	CreatedBy string         `json:"createdBy"`
	CreatedAt string         `json:"createdAt"`
}

func New(db *sql.DB, now func() time.Time) *Service {
	if now == nil {
		now = time.Now
	}
	return &Service{db, now}
}

type queryer interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func latest(ctx context.Context, q queryer, app string, device *string) (map[string]any, int, error) {
	var b string
	var ver int
	e := q.QueryRowContext(ctx, `SELECT values_json,version FROM app_configs WHERE app_id=? AND device_id IS ? ORDER BY version DESC LIMIT 1`, app, device).Scan(&b, &ver)
	if errors.Is(e, sql.ErrNoRows) {
		return map[string]any{}, 0, nil
	}
	if e != nil {
		return nil, 0, e
	}
	var v map[string]any
	e = json.Unmarshal([]byte(b), &v)
	return v, ver, e
}
func merge(dst, src map[string]any) {
	for k, v := range src {
		if sub, ok := v.(map[string]any); ok {
			d, ok := dst[k].(map[string]any)
			if !ok {
				d = map[string]any{}
				dst[k] = d
			}
			merge(d, sub)
		} else {
			dst[k] = v
		}
	}
}
func effective(ctx context.Context, q queryer, app string, device *string, m map[string]any) (map[string]any, int, error) {
	v := defaults(m)
	a, av, e := latest(ctx, q, app, nil)
	if e != nil {
		return nil, 0, e
	}
	merge(v, a)
	ver := av
	if device != nil {
		d, dv, e := latest(ctx, q, app, device)
		if e != nil {
			return nil, 0, e
		}
		merge(v, d)
		if dv > ver {
			ver = dv
		}
	}
	return v, ver, nil
}
func separate(m, v map[string]any, prefix string, aliases map[string]string) {
	props, _ := m["properties"].(map[string]any)
	for k, x := range v {
		child, ok := props[k].(map[string]any)
		if !ok {
			continue
		}
		path := k
		if prefix != "" {
			path = prefix + "." + k
		}
		if _, ok := child["x-smush-secret"]; ok {
			if s, ok := x.(string); ok {
				aliases[path] = s
			}
			delete(v, k)
		} else if sub, ok := x.(map[string]any); ok {
			separate(child, sub, path, aliases)
		}
	}
}
func (s *Service) Effective(ctx context.Context, app string, device *string, schema json.RawMessage) (map[string]any, map[string]string, int, error) {
	m, e := parse(schema)
	if e != nil {
		return nil, nil, 0, e
	}
	v, ver, e := effective(ctx, s.db, app, device, m)
	if e != nil {
		return nil, nil, 0, e
	}
	if errs := Validate(schema, v); len(errs) > 0 {
		return nil, nil, 0, invalid(errs)
	}
	a := map[string]string{}
	separate(m, v, "", a)
	return v, a, ver, nil
}
func changes(old, new map[string]any) []Change {
	keys := map[string]bool{}
	for k := range old {
		keys[k] = true
	}
	for k := range new {
		keys[k] = true
	}
	out := []Change{}
	for k := range keys {
		if !reflect.DeepEqual(old[k], new[k]) {
			out = append(out, Change{k, old[k], new[k]})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}
func (s *Service) Set(ctx context.Context, app string, device *string, schema json.RawMessage, values map[string]any, by string, dry bool) (int, []Change, error) {
	m, e := parse(schema)
	if e != nil {
		return 0, nil, e
	}
	if values == nil {
		return 0, nil, httpx.Errorf(httpx.CodeInvalidArgument, "values must be an object")
	}
	tx, e := s.db.BeginTx(ctx, nil)
	if e != nil {
		return 0, nil, e
	}
	defer tx.Rollback()
	old, _, e := latest(ctx, tx, app, device)
	if e != nil {
		return 0, nil, e
	}
	v := defaults(m)
	if device != nil {
		a, _, err := latest(ctx, tx, app, nil)
		if err != nil {
			return 0, nil, err
		}
		merge(v, a)
	}
	merge(v, values)
	if errs := Validate(schema, v); len(errs) > 0 {
		return 0, nil, invalid(errs)
	}
	var max int
	e = tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(version),0) FROM app_configs WHERE app_id=?`, app).Scan(&max)
	if e != nil {
		return 0, nil, e
	}
	version := max + 1
	diff := changes(old, values)
	if dry {
		return version, diff, nil
	}
	b, e := json.Marshal(values)
	if e != nil {
		return 0, nil, httpx.Errorf(httpx.CodeInvalidArgument, "invalid values")
	}
	id, e := uuid.NewV7()
	if e != nil {
		return 0, nil, e
	}
	_, e = tx.ExecContext(ctx, `INSERT INTO app_configs(id,app_id,device_id,version,values_json,created_by,created_at) VALUES(?,?,?,?,?,?,?)`, id.String(), app, device, version, string(b), by, s.now().UTC().Format(time.RFC3339Nano))
	if e != nil {
		return 0, nil, e
	}
	if e = tx.Commit(); e != nil {
		return 0, nil, e
	}
	return version, diff, nil
}
func (s *Service) History(ctx context.Context, app string, device *string) ([]Version, error) {
	rows, e := s.db.QueryContext(ctx, `SELECT version,values_json,created_by,created_at FROM app_configs WHERE app_id=? AND device_id IS ? ORDER BY version DESC`, app, device)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := []Version{}
	for rows.Next() {
		var v Version
		var b string
		if e = rows.Scan(&v.Version, &b, &v.CreatedBy, &v.CreatedAt); e != nil {
			return nil, e
		}
		if e = json.Unmarshal([]byte(b), &v.Values); e != nil {
			return nil, e
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
func (s *Service) Rollback(ctx context.Context, app string, device *string, to int, schema json.RawMessage, by string) (int, error) {
	var b string
	e := s.db.QueryRowContext(ctx, `SELECT values_json FROM app_configs WHERE app_id=? AND device_id IS ? AND version=?`, app, device, to).Scan(&b)
	if errors.Is(e, sql.ErrNoRows) {
		return 0, httpx.Errorf(httpx.CodeNotFound, "config version not found")
	}
	if e != nil {
		return 0, e
	}
	var v map[string]any
	if e = json.Unmarshal([]byte(b), &v); e != nil {
		return 0, e
	}
	n, _, e := s.Set(ctx, app, device, schema, v, by, false)
	return n, e
}
func (s *Service) ForDevice(ctx context.Context, app, device string, schema json.RawMessage) (map[string]any, error) {
	v, a, n, e := s.Effective(ctx, app, &device, schema)
	if e != nil {
		return nil, e
	}
	return map[string]any{"values": v, "aliases": a, "version": n}, nil
}
