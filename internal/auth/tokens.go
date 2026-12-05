package auth

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/dbirks/smush/internal/audit"
	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/store"
)

var (
	// errNotRedeemable: the bootstrap token is unknown, used, revoked or expired.
	errNotRedeemable = errors.New("auth: bootstrap token not redeemable")
	// errAlreadyExist: an administrator already exists (bootstrap lost a race).
	errAlreadyExist = errors.New("auth: administrator already exists")
)

// subtleEqual compares two secrets in constant time.
func subtleEqual(a, b []byte) bool {
	return subtle.ConstantTimeCompare(a, b) == 1
}

// tokenRow is one admin_tokens record with the secret removed.
type tokenRow struct {
	id        string
	adminID   string
	kind      string
	label     string
	scopes    []string
	appIDs    []string
	createdAt time.Time
	expiresAt *time.Time
	usedAt    *time.Time
	revokedAt *time.Time
}

// Token is the public (secret-free) view of an admin token.
type Token struct {
	ID        string     `json:"id"`
	AdminID   string     `json:"adminId"`
	Kind      string     `json:"kind"`
	Label     string     `json:"label"`
	Scopes    []string   `json:"scopes"`
	AppIDs    []string   `json:"appIds"`
	CreatedAt time.Time  `json:"createdAt"`
	ExpiresAt *time.Time `json:"expiresAt,omitempty"`
	UsedAt    *time.Time `json:"usedAt,omitempty"`
	RevokedAt *time.Time `json:"revokedAt,omitempty"`
}

func (r *tokenRow) public() Token {
	return Token{
		ID: r.id, AdminID: r.adminID, Kind: r.kind, Label: r.label,
		Scopes: r.scopes, AppIDs: r.appIDs, CreatedAt: r.createdAt,
		ExpiresAt: r.expiresAt, UsedAt: r.usedAt, RevokedAt: r.revokedAt,
	}
}

func nullTime(t *time.Time) any {
	if t == nil {
		return nil
	}
	return store.FormatTime(*t)
}

func scanNullableTime(s sql.NullString) *time.Time {
	if !s.Valid || s.String == "" {
		return nil
	}
	t := parseTimeOrZero(s.String)
	return &t
}

const insertTokenSQL = `INSERT INTO admin_tokens
	(id, token_hash, admin_id, kind, label, scopes, app_ids, created_at, expires_at, used_at, revoked_at)
	VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, NULL, NULL)`

// Bootstrap implements first-run setup (S-03): when no administrator exists it creates the
// single admin account "admin" with a NULL password hash and a one-time bootstrap token
// (scopes ["admin"], valid BootstrapTTL, single use) and returns the plaintext token. When an
// administrator already exists it returns created=false and no token. There is no default password.
func (s *Service) Bootstrap(ctx context.Context) (token string, created bool, err error) {
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM administrators`).Scan(&n); err != nil {
		return "", false, errInternal("count administrators", err)
	}
	if n > 0 {
		return "", false, nil
	}
	plain, hash, err := newToken()
	if err != nil {
		return "", false, err
	}
	adminID := newID()
	now := s.now()
	err = s.retry(ctx, func() error {
		return store.Tx(ctx, s.db, func(tx *sql.Tx) error {
			var m int
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM administrators`).Scan(&m); err != nil {
				return err
			}
			if m > 0 {
				return errAlreadyExist
			}
			ts := store.FormatTime(now)
			if _, err := tx.ExecContext(ctx,
				`INSERT INTO administrators (id, username, password_hash, created_at, updated_at)
				 VALUES (?, ?, NULL, ?, ?)`, adminID, AdminUsername, ts, ts); err != nil {
				return err
			}
			exp := store.FormatTime(now.Add(BootstrapTTL))
			if _, err := tx.ExecContext(ctx, insertTokenSQL,
				newID(), hash, adminID, "bootstrap", "bootstrap",
				encodeJSON([]string{"admin"}), "[]", ts, exp); err != nil {
				return err
			}
			return nil
		})
	})
	if errors.Is(err, errAlreadyExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, errInternal("bootstrap", err)
	}
	return plain, true, nil
}

// RedeemBootstrap exchanges a valid, unused, unexpired bootstrap token for a permanent CLI
// token (kind cli, scopes ["admin"], no expiry) owned by the admin. Marking the bootstrap token
// used and issuing the CLI token is transactional and single-use under concurrency. Reused or
// expired tokens yield an UNAUTHENTICATED *httpx.Problem.
func (s *Service) RedeemBootstrap(ctx context.Context, token, label string) (string, error) {
	if !strings.HasPrefix(token, TokenPrefix) {
		return "", errUnauth("invalid bootstrap token")
	}
	hash := hashSecret(token)
	plain, cliHash, err := newToken()
	if err != nil {
		return "", err
	}
	cliID := newID()
	err = s.retry(ctx, func() error {
		return store.Tx(ctx, s.db, func(tx *sql.Tx) error {
			now := s.now()
			// Guarded update: exactly one concurrent caller can flip used_at from NULL.
			res, err := tx.ExecContext(ctx,
				`UPDATE admin_tokens SET used_at = ?
				 WHERE token_hash = ? AND kind = 'bootstrap' AND used_at IS NULL
				   AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at > ?)`,
				store.FormatTime(now), hash, store.FormatTime(now))
			if err != nil {
				return err
			}
			n, err := res.RowsAffected()
			if err != nil {
				return err
			}
			if n != 1 {
				return errNotRedeemable
			}
			var adminID string
			if err := tx.QueryRowContext(ctx,
				`SELECT admin_id FROM admin_tokens WHERE token_hash = ?`, hash).Scan(&adminID); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, insertTokenSQL,
				cliID, cliHash, adminID, "cli", label,
				encodeJSON([]string{"admin"}), "[]", store.FormatTime(now), nil); err != nil {
				return err
			}
			// S-03: first-run setup is an administrative change, journalled with the token it mints.
			// A failed redemption (unknown/used/expired token) records nothing on purpose: the route is
			// AuthNone, so journalling failures would let any anonymous caller append to the trail.
			return audit.AdminTx(ctx, s.db, s.now, tx, "admin.bootstrap", adminID, audit.OK, map[string]any{
				"label": label, "kind": "cli",
			})
		})
	})
	if errors.Is(err, errNotRedeemable) || errors.Is(err, sql.ErrNoRows) {
		return "", errUnauth("invalid bootstrap token")
	}
	if err != nil {
		return "", errInternal("redeem bootstrap", err)
	}
	return plain, nil
}

// CreateToken issues a scoped CLI token for adminID. scopes must be non-empty and known;
// appIDs restricts the token to specific apps (empty = all). ttl <= 0 means no expiry.
func (s *Service) CreateToken(ctx context.Context, adminID, label string, scopes, appIDs []string, ttl time.Duration) (string, error) {
	if err := ValidateScopes(scopes); err != nil {
		return "", err
	}
	if label == "" {
		return "", httpx.Errorf(httpx.CodeInvalidArgument, "token label is required")
	}
	var one int
	if err := s.db.QueryRowContext(ctx, `SELECT 1 FROM administrators WHERE id = ?`, adminID).Scan(&one); err == sql.ErrNoRows {
		return "", httpx.Errorf(httpx.CodeNotFound, "administrator not found")
	} else if err != nil {
		return "", errInternal("lookup admin", err)
	}
	plain, hash, err := newToken()
	if err != nil {
		return "", err
	}
	if appIDs == nil {
		appIDs = []string{}
	}
	now := s.now()
	var exp *time.Time
	if ttl > 0 {
		e := now.Add(ttl)
		exp = &e
	}
	_, err = s.db.ExecContext(ctx, insertTokenSQL,
		newID(), hash, adminID, "cli", label,
		encodeJSON(scopes), encodeJSON(appIDs), store.FormatTime(now), nullTime(exp))
	if err != nil {
		return "", errInternal("create token", err)
	}
	return plain, nil
}

// ListTokens returns all admin tokens (without secrets), newest first.
func (s *Service) ListTokens(ctx context.Context) ([]Token, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, admin_id, kind, label, scopes, app_ids, created_at, expires_at, used_at, revoked_at
		 FROM admin_tokens ORDER BY created_at DESC, id`)
	if err != nil {
		return nil, errInternal("list tokens", err)
	}
	defer rows.Close()
	var out []Token
	for rows.Next() {
		var (
			r                  tokenRow
			scopes, appIDs     string
			created            string
			exp, used, revoked sql.NullString
		)
		if err := rows.Scan(&r.id, &r.adminID, &r.kind, &r.label, &scopes, &appIDs,
			&created, &exp, &used, &revoked); err != nil {
			return nil, errInternal("list tokens", err)
		}
		r.scopes = decodeStringList(scopes)
		r.appIDs = decodeStringList(appIDs)
		r.createdAt = parseTimeOrZero(created)
		r.expiresAt = scanNullableTime(exp)
		r.usedAt = scanNullableTime(used)
		r.revokedAt = scanNullableTime(revoked)
		out = append(out, r.public())
	}
	return out, rows.Err()
}

// RevokeToken marks the token id revoked; authentication using it fails immediately.
func (s *Service) RevokeToken(ctx context.Context, id string) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE admin_tokens SET revoked_at = ? WHERE id = ? AND revoked_at IS NULL`,
		s.nowTS(), id)
	if err != nil {
		return errInternal("revoke token", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return errInternal("revoke token", err)
	}
	if n == 0 {
		return httpx.Errorf(httpx.CodeNotFound, "token not found or already revoked")
	}
	return nil
}

// actorForToken resolves a CLI bearer token to an admin actor.
func (s *Service) actorForToken(ctx context.Context, token, clientIP string) (*httpx.Actor, error) {
	if len(token) <= len(TokenPrefix) {
		return nil, errUnauth("invalid admin token")
	}
	var (
		r            tokenRow
		scopes, apps string
		expires      sql.NullString
		revoked      sql.NullString
	)
	err := s.db.QueryRowContext(ctx,
		`SELECT admin_id, scopes, app_ids, expires_at, revoked_at FROM admin_tokens
		 WHERE token_hash = ? AND kind = 'cli'`, hashSecret(token)).
		Scan(&r.adminID, &scopes, &apps, &expires, &revoked)
	if err == sql.ErrNoRows {
		return nil, errUnauth("invalid admin token")
	}
	if err != nil {
		return nil, errInternal("lookup token", err)
	}
	if revoked.Valid {
		return nil, errUnauth("token revoked")
	}
	if expires.Valid && !s.now().Before(parseTimeOrZero(expires.String)) {
		return nil, errUnauth("token expired")
	}
	r.scopes = decodeStringList(scopes)
	r.appIDs = decodeStringList(apps)
	return &httpx.Actor{Kind: httpx.ActorAdmin, ID: r.adminID, Scopes: r.scopes, AppIDs: r.appIDs, ClientIP: clientIP}, nil
}
