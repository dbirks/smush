package appconfig

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/dbirks/smush/internal/audit"
	"github.com/dbirks/smush/internal/httpx"
	"github.com/google/uuid"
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

func valuesEqual(a, b any) bool {
	if na, okA := number(a); okA {
		if nb, okB := number(b); okB {
			return na == nb
		}
	}
	return reflect.DeepEqual(a, b)
}

func changedKeyPaths(old, new map[string]any) []string {
	out := []string{}
	collectChangedPaths(old, new, "", &out)
	sort.Strings(out)
	return out
}

func collectChangedPaths(old, new map[string]any, prefix string, out *[]string) {
	keys := map[string]bool{}
	for k := range old {
		keys[k] = true
	}
	for k := range new {
		keys[k] = true
	}
	for k := range keys {
		ov, oOk := old[k]
		nv, nOk := new[k]
		if oOk && nOk && valuesEqual(ov, nv) {
			continue
		}
		path := k
		if prefix != "" {
			path = prefix + "." + k
		}
		om, omOk := ov.(map[string]any)
		nm, nmOk := nv.(map[string]any)
		if (omOk && nmOk) || (omOk && !nOk && len(om) > 0) || (nmOk && !oOk && len(nm) > 0) {
			if len(om) > 0 || len(nm) > 0 {
				collectChangedPaths(om, nm, path, out)
				continue
			}
		}
		*out = append(*out, path)
	}
}

// versionAllocateAttempts bounds the retry loop in insertVersion. SQLite serialises writers, so a
// retry is only needed for the narrow busy-snapshot / duplicate-version windows described below.
const versionAllocateAttempts = 24

// nextVersion reads the version a dry-run Set would allocate.
func (s *Service) nextVersion(ctx context.Context, app string) (int, error) {
	var max int
	if e := s.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(version),0) FROM app_configs WHERE app_id=?`, app).Scan(&max); e != nil {
		return 0, e
	}
	return max + 1, nil
}

// allocSQL allocates the version inside the INSERT itself. The statement is the first one of its
// transaction, so SQLite takes the write lock and reads MAX(version) in the same snapshot: two
// concurrent Set calls cannot both see the same maximum, and the unique index from migration
// 002_appconfig_unique makes any residual duplicate a constraint error rather than a lost write.
const allocSQL = `INSERT INTO app_configs(id,app_id,device_id,version,values_json,created_by,created_at)
SELECT ?,?,?,(SELECT COALESCE(MAX(version),0)+1 FROM app_configs WHERE app_id=?),?,?,?`

// insertVersion commits one config row with an atomically allocated version and returns it. It
// retries while SQLite reports a transient write conflict (busy snapshot or, defensively, a
// duplicate version produced by a racing writer).
func (s *Service) insertVersion(ctx context.Context, id, app string, device *string, valuesJSON, by, action string, rollbackTo *int, changedPaths []string) (int, error) {
	var lastErr error
	for attempt := 0; attempt < versionAllocateAttempts; attempt++ {
		var version int
		version, lastErr = s.insertVersionOnce(ctx, id, app, device, valuesJSON, by, action, rollbackTo, changedPaths)
		if lastErr == nil {
			return version, nil
		}
		if ctx.Err() != nil || !retryableAllocation(lastErr) {
			return 0, lastErr
		}
		select {
		case <-ctx.Done():
			return 0, ctx.Err()
		case <-time.After(time.Duration(1+attempt%8) * time.Millisecond):
		}
	}
	return 0, lastErr
}

func (s *Service) insertVersionOnce(ctx context.Context, id, app string, device *string, valuesJSON, by, action string, rollbackTo *int, changedPaths []string) (int, error) {
	tx, e := s.db.BeginTx(ctx, nil)
	if e != nil {
		return 0, e
	}
	defer tx.Rollback()
	if _, e = tx.ExecContext(ctx, allocSQL, id, app, device, app, valuesJSON, by, s.now().UTC().Format(time.RFC3339Nano)); e != nil {
		return 0, e
	}
	var version int
	if e = tx.QueryRowContext(ctx, `SELECT version FROM app_configs WHERE id=?`, id).Scan(&version); e != nil {
		return 0, e
	}
	var fromVersion int
	if e = tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(version),0) FROM app_configs WHERE app_id=? AND device_id IS ? AND version < ?`, app, device, version).Scan(&fromVersion); e != nil {
		return 0, e
	}
	if e = s.recordAuditTx(ctx, tx, app, device, by, action, fromVersion, version, rollbackTo, changedPaths); e != nil {
		return 0, e
	}
	if e = tx.Commit(); e != nil {
		return 0, e
	}
	return version, nil
}

func (s *Service) recordAuditTx(ctx context.Context, tx *sql.Tx, app string, device *string, by, action string, fromVersion, toVersion int, rollbackTo *int, changedPaths []string) error {
	actorKind := string(httpx.ActorAdmin)
	actorID := by
	if actor := httpx.ActorFrom(ctx); actor.Kind != httpx.ActorAnonymous {
		actorKind = string(actor.Kind)
		if actorID == "" {
			actorID = actor.ID
		}
	}
	var dev any
	if device != nil {
		dev = *device
	}
	if changedPaths == nil {
		changedPaths = []string{}
	}
	ectx := map[string]any{
		"deviceId":     dev,
		"fromVersion":  fromVersion,
		"toVersion":    toVersion,
		"changedPaths": changedPaths,
	}
	if rollbackTo != nil {
		ectx["targetVersion"] = *rollbackTo
	}
	return audit.New(s.db, s.now).RecordTx(ctx, tx, audit.Event{
		ActorKind: actorKind,
		ActorID:   actorID,
		Action:    action,
		Target:    app,
		Outcome:   audit.OK,
		Context:   ectx,
	})
}

// retryableAllocation reports the two transient failures insertVersion can recover from: SQLite
// busy/locked (including SQLITE_BUSY_SNAPSHOT escalations, which the busy timeout does not cover)
// and a duplicate version from a writer that committed first.
func retryableAllocation(err error) bool {
	if err == nil {
		return false
	}
	m := strings.ToLower(err.Error())
	return strings.Contains(m, "database is locked") ||
		strings.Contains(m, "database table is locked") ||
		strings.Contains(m, "sqlite_busy") ||
		strings.Contains(m, "unique constraint failed") ||
		strings.Contains(m, "sqlite_constraint")
}

func (s *Service) Set(ctx context.Context, app string, device *string, schema json.RawMessage, values map[string]any, by string, dry bool) (int, []Change, error) {
	return s.set(ctx, app, device, schema, values, by, dry, "appconfig.set", nil)
}

func (s *Service) set(ctx context.Context, app string, device *string, schema json.RawMessage, values map[string]any, by string, dry bool, action string, rollbackTo *int) (int, []Change, error) {
	m, e := parse(schema)
	if e != nil {
		return 0, nil, e
	}
	if values == nil {
		return 0, nil, httpx.Errorf(httpx.CodeInvalidArgument, "values must be an object")
	}
	// The reads that build the diff and validate the merge are deliberately outside the write
	// transaction: keeping the allocating INSERT as the first statement of its transaction is what
	// makes the version counter atomic (M1-R-008). A concurrent Set may therefore report a diff
	// against a one-version-stale baseline; the stored row and its version stay correct.
	old, _, e := latest(ctx, s.db, app, device)
	if e != nil {
		return 0, nil, e
	}
	v := defaults(m)
	if device != nil {
		a, _, err := latest(ctx, s.db, app, nil)
		if err != nil {
			return 0, nil, err
		}
		merge(v, a)
	}
	merge(v, values)
	if errs := Validate(schema, v); len(errs) > 0 {
		return 0, nil, invalid(errs)
	}
	diff := changes(old, values)
	if dry {
		n, err := s.nextVersion(ctx, app)
		if err != nil {
			return 0, nil, err
		}
		return n, diff, nil
	}
	b, e := json.Marshal(values)
	if e != nil {
		return 0, nil, httpx.Errorf(httpx.CodeInvalidArgument, "invalid values")
	}
	id, e := uuid.NewV7()
	if e != nil {
		return 0, nil, e
	}
	version, e := s.insertVersion(ctx, id.String(), app, device, string(b), by, action, rollbackTo, changedKeyPaths(old, values))
	if e != nil {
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
	n, _, e := s.set(ctx, app, device, schema, v, by, false, "appconfig.rollback", &to)
	return n, e
}
func (s *Service) ForDevice(ctx context.Context, app, device string, schema json.RawMessage) (map[string]any, error) {
	v, a, n, e := s.Effective(ctx, app, &device, schema)
	if e != nil {
		return nil, e
	}
	return map[string]any{"values": v, "aliases": a, "version": n}, nil
}
