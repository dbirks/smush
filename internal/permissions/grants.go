package permissions

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"github.com/dbirks/smush/internal/audit"
	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/store"
	"github.com/google/uuid"
	"time"
)

type Grant struct {
	ID          string         `json:"id"`
	AppID       string         `json:"appId"`
	DeviceID    *string        `json:"deviceId,omitempty"`
	Capability  string         `json:"capability"`
	Decision    string         `json:"decision"`
	Constraints map[string]any `json:"constraints"`
	ExpiresAt   *time.Time     `json:"expiresAt,omitempty"`
	CreatedBy   string         `json:"createdBy"`
	CreatedAt   time.Time      `json:"createdAt"`
	RevokedAt   *time.Time     `json:"revokedAt,omitempty"`
}
type Auditor interface {
	Record(context.Context, audit.Event) error
}
type Service struct {
	db    *sql.DB
	reg   *Registry
	audit Auditor
	now   func() time.Time
}

func New(db *sql.DB, reg *Registry, a Auditor, now func() time.Time) *Service {
	if now == nil {
		now = time.Now
	}
	return &Service{db, reg, a, now}
}
func (s *Service) Grant(ctx context.Context, appID string, deviceID *string, capability, decision string, constraints map[string]any, expires *time.Time, by string) (*Grant, error) {
	if appID == "" || capability == "" || by == "" || (decision != "allow" && decision != "deny") || (deviceID != nil && *deviceID == "") {
		return nil, httpx.Errorf(httpx.CodeInvalidArgument, "invalid grant")
	}
	known := false
	for _, m := range s.reg.All() {
		if m.Grant != nil && (*m.Grant == capability || m.ID == capability) {
			known = true
			break
		}
	}
	if !known {
		return nil, httpx.Errorf(httpx.CodeInvalidArgument, "unknown grant capability")
	}
	if constraints == nil {
		constraints = map[string]any{}
	}
	b, err := json.Marshal(constraints)
	if err != nil {
		return nil, httpx.Errorf(httpx.CodeInvalidArgument, "invalid constraints")
	}
	id, err := uuid.NewV7()
	if err != nil {
		return nil, err
	}
	g := &Grant{ID: id.String(), AppID: appID, DeviceID: deviceID, Capability: capability, Decision: decision, Constraints: constraints, ExpiresAt: expires, CreatedBy: by, CreatedAt: s.now().UTC()}
	var exp any
	if expires != nil {
		v := expires.UTC().Format(time.RFC3339Nano)
		exp = v
	}
	// RR9-004: the grant row and its audit event commit together. A production auditor that
	// supports RecordTx is written inside the transaction, so an audit write failure rolls the
	// grant back instead of leaving an active but unaudited grant behind.
	txAudit, transactional := s.audit.(interface {
		RecordTx(context.Context, *sql.Tx, audit.Event) error
	})
	err = store.Tx(ctx, s.db, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO grants (id,app_id,device_id,capability,decision,constraints,expires_at,created_by,created_at) VALUES (?,?,?,?,?,?,?,?,?)`, g.ID, appID, deviceID, capability, decision, string(b), exp, by, g.CreatedAt.Format(time.RFC3339Nano)); err != nil {
			return err
		}
		if transactional {
			return txAudit.RecordTx(ctx, tx, audit.Event{Action: "grant.create", Target: g.ID, Outcome: audit.OK})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if s.audit != nil && !transactional {
		if err := s.audit.Record(ctx, audit.Event{Action: "grant.create", Target: g.ID, Outcome: audit.OK}); err != nil {
			return nil, err
		}
	}
	return g, nil
}
func (s *Service) Revoke(ctx context.Context, id string) error {
	by := httpx.ActorFrom(ctx).ID
	if by == "" {
		by = "system"
	}
	txAudit, transactional := s.audit.(interface {
		RecordTx(context.Context, *sql.Tx, audit.Event) error
	})
	err := store.Tx(ctx, s.db, func(tx *sql.Tx) error {
		now := s.now().UTC().Format(time.RFC3339Nano)
		res, err := tx.ExecContext(ctx, `INSERT INTO grant_revocations (grant_id, app_id, device_id, capability, decision, constraints, expires_at, revoked_at, revoked_by) SELECT id, app_id, device_id, capability, decision, constraints, expires_at, ?, ? FROM grants WHERE id = ? AND revoked_at IS NULL`, now, by, id)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return httpx.Errorf(httpx.CodeNotFound, "grant not found")
		}
		_, err = tx.ExecContext(ctx, `UPDATE grants SET revoked_at=? WHERE id=? AND revoked_at IS NULL`, now, id)
		if err != nil {
			return err
		}
		if transactional {
			return txAudit.RecordTx(ctx, tx, audit.Event{Action: "grant.revoke", Target: id, Outcome: audit.OK})
		}
		return nil
	})
	if err == nil && s.audit != nil && !transactional {
		return s.audit.Record(ctx, audit.Event{Action: "grant.revoke", Target: id, Outcome: audit.OK})
	}
	return err
}
func (s *Service) List(ctx context.Context, appID string) ([]Grant, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id,app_id,device_id,capability,decision,constraints,expires_at,created_by,created_at,revoked_at FROM grants WHERE app_id=? ORDER BY created_at,id`, appID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Grant{}
	for rows.Next() {
		var g Grant
		var dev, exp, rev sql.NullString
		var created, cons string
		if err := rows.Scan(&g.ID, &g.AppID, &dev, &g.Capability, &g.Decision, &cons, &exp, &g.CreatedBy, &created, &rev); err != nil {
			return nil, err
		}
		if dev.Valid {
			g.DeviceID = &dev.String
		}
		if err = json.Unmarshal([]byte(cons), &g.Constraints); err != nil {
			return nil, err
		}
		if g.CreatedAt, err = time.Parse(time.RFC3339Nano, created); err != nil {
			return nil, err
		}
		if exp.Valid {
			t, e := time.Parse(time.RFC3339Nano, exp.String)
			if e != nil {
				return nil, e
			}
			g.ExpiresAt = &t
		}
		if rev.Valid {
			t, e := time.Parse(time.RFC3339Nano, rev.String)
			if e != nil {
				return nil, e
			}
			g.RevokedAt = &t
		}
		out = append(out, g)
	}
	return out, rows.Err()
}

type Decision struct {
	Method  string `json:"method"`
	Allowed bool   `json:"allowed"`
	Reason  string `json:"reason"`
	Grant   string `json:"grant,omitempty"`
}

func (s *Service) decide(m Method, device, platform string, requested []string, grants []Grant) Decision {
	d := Decision{Method: m.ID}
	if !supports(m, platform) {
		d.Reason = "unsupported-target"
		return d
	}
	if m.Grant == nil {
		d.Allowed = true
		d.Reason = "always-allowed"
		return d
	}
	d.Grant = *m.Grant
	found := false
	for _, v := range requested {
		if v == m.ID || v == *m.Grant {
			found = true
			break
		}
	}
	if !found {
		d.Reason = "not-requested"
		return d
	}
	allow, deny, expired := false, false, false
	for _, g := range grants {
		if g.RevokedAt != nil || (g.DeviceID != nil && *g.DeviceID != device) || (g.Capability != *m.Grant && g.Capability != m.ID) {
			continue
		}
		if g.ExpiresAt != nil && !g.ExpiresAt.After(s.now()) {
			expired = true
			continue
		}
		if g.Decision == "deny" {
			deny = true
		} else if g.Decision == "allow" {
			allow = true
		}
	}
	switch {
	case deny:
		d.Reason = "denied"
	case allow:
		d.Allowed = true
		d.Reason = "granted"
	case expired:
		d.Reason = "expired"
	default:
		d.Reason = "no-grant"
	}
	return d
}
func (s *Service) Authorize(ctx context.Context, appID, deviceID, platform string, requested []string, method string, version int) (Decision, error) {
	m, err := s.reg.Get(method, version)
	var d Decision
	if err != nil {
		d = Decision{Method: method, Reason: "unknown-method"}
		var p *httpx.Problem
		if errors.As(err, &p) && p.Code == httpx.CodeIncompatible {
			d.Reason = "incompatible-version"
		}
	} else {
		gs, e := s.List(ctx, appID)
		if e != nil {
			return Decision{}, e
		}
		d = s.decide(m, deviceID, platform, requested, gs)
	}
	if d.Allowed {
		return d, nil
	}
	if s.audit != nil {
		if e := s.audit.Record(ctx, audit.Event{Action: "capability.denied", Target: appID, Outcome: audit.Denied, Context: map[string]any{"method": method, "reason": d.Reason, "deviceId": deviceID}}); e != nil {
			return d, e
		}
	}
	return d, &httpx.Problem{Code: httpx.CodeDenied, Message: "capability denied", Details: map[string]any{"method": method, "reason": d.Reason}}
}
func (s *Service) Matrix(ctx context.Context, appID, deviceID, platform string, requested []string) ([]Decision, error) {
	gs, err := s.List(ctx, appID)
	if err != nil {
		return nil, err
	}
	out := []Decision{}
	for _, m := range s.reg.All() {
		out = append(out, s.decide(m, deviceID, platform, requested, gs))
	}
	return out, nil
}
func (s *Service) SyncGrants(ctx context.Context, appID, deviceID string) ([]map[string]any, error) {
	gs, err := s.List(ctx, appID)
	if err != nil {
		return nil, err
	}
	out := []map[string]any{}
	for _, g := range gs {
		if g.RevokedAt != nil || (g.DeviceID != nil && *g.DeviceID != deviceID) || (g.ExpiresAt != nil && !g.ExpiresAt.After(s.now())) {
			continue
		}
		out = append(out, map[string]any{"capability": g.Capability, "decision": g.Decision, "expiresAt": g.ExpiresAt})
	}
	return out, nil
}

// DeviceGrants returns the effective live decisions for a device. A live deny
// overrides an allow for the same app and capability.
func (s *Service) DeviceGrants(ctx context.Context, deviceID string) ([]Grant, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT app_id, capability, decision, expires_at FROM grants WHERE revoked_at IS NULL AND (device_id IS NULL OR device_id=?) ORDER BY app_id, capability`, deviceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Grant{}
	indices := map[string]int{}
	for rows.Next() {
		var g Grant
		var expiry sql.NullString
		if err := rows.Scan(&g.AppID, &g.Capability, &g.Decision, &expiry); err != nil {
			return nil, err
		}
		if expiry.Valid {
			t, err := time.Parse(time.RFC3339Nano, expiry.String)
			if err != nil {
				return nil, err
			}
			if !t.After(s.now()) {
				continue
			}
			g.ExpiresAt = &t
		}
		key := g.AppID + "\x00" + g.Capability
		if i, ok := indices[key]; ok {
			current := &out[i]
			if current.Decision == "deny" && g.Decision == "allow" {
				continue
			}
			if current.Decision == g.Decision && (current.ExpiresAt == nil || (g.ExpiresAt != nil && !g.ExpiresAt.After(*current.ExpiresAt))) {
				continue
			}
			*current = g
		} else {
			indices[key] = len(out)
			out = append(out, g)
		}
	}
	return out, rows.Err()
}
