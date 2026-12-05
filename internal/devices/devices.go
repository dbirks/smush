package devices

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/dbirks/smush/internal/audit"
	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/store"
)

// Device is one enrolled device row (devices table, docs/ARCHITECTURE.md §5).
type Device struct {
	ID             string          `json:"id"`
	Label          string          `json:"label"`
	Platform       string          `json:"platform"`
	Thumbprint     string          `json:"jwkThumbprint"`
	RuntimeVersion string          `json:"runtimeVersion"`
	Features       json.RawMessage `json:"features"`
	Status         string          `json:"status"`
	CreatedAt      time.Time       `json:"createdAt"`
	LastSeenAt     *time.Time      `json:"lastSeenAt,omitempty"`
	RevokedAt      *time.Time      `json:"revokedAt,omitempty"`
}

// Service manages device records and key-bound tokens.
type Service struct {
	db  *sql.DB
	now func() time.Time

	// TrustProxy lets RequestURL honour X-Forwarded-Proto; set by the api wiring when
	// the server sits behind a trusted proxy.
	TrustProxy bool
	// IatSkew is the allowed iat skew for DPoP proofs (default IatSkew = 60s).
	IatSkew time.Duration

	// refreshLimit bounds unauthenticated /auth/refresh attempts per client IP
	// over a sliding window (M3-001). In-memory: it resets on restart.
	refreshLimit *slidingLimiter
}

// New returns a devices service over db with the injected clock.
func New(db *sql.DB, now func() time.Time) *Service {
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	return &Service{
		db:           db,
		now:          now,
		IatSkew:      IatSkew,
		refreshLimit: newSlidingLimiter(MaxRefreshAttemptsPerIP, refreshRateWindow, refreshLimiterMaxKeys),
	}
}

// CreateFromEnrollment inserts the devices row (status active) for an approved
// enrollment. The caller must hold the transaction (same tx as the enrollment state
// change). Returns the new device id.
func (s *Service) CreateFromEnrollment(ctx context.Context, tx *sql.Tx, label, platform, jwkJSON, thumbprint, runtimeVersion string) (string, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return "", fmt.Errorf("devices: id: %w", err)
	}
	features := json.RawMessage("{}")
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO devices (id, label, platform, jwk_thumbprint, public_jwk, runtime_version, features, status, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, 'active', ?)`,
		id.String(), label, platform, thumbprint, string(jwkJSON), runtimeVersion, features,
		store.FormatTime(s.now().UTC())); err != nil {
		return "", fmt.Errorf("devices: insert device: %w", err)
	}
	return id.String(), nil
}

// IssueTokens issues a fresh access/refresh pair (new rotation family) for a device,
// storing only sha256 hashes bound to the device key thumbprint. The caller must hold
// the transaction.
func (s *Service) IssueTokens(ctx context.Context, tx *sql.Tx, deviceID, thumbprint string) (access, refresh string, err error) {
	var status, storedThumbprint string
	if err := tx.QueryRowContext(ctx, `SELECT status, jwk_thumbprint FROM devices WHERE id = ?`, deviceID).Scan(&status, &storedThumbprint); err != nil {
		return "", "", err
	}
	if status != "active" || storedThumbprint != thumbprint {
		return "", "", httpx.Errorf(httpx.CodeDenied, "device is not active or key does not match")
	}
	family, err := uuid.NewV7()
	if err != nil {
		return "", "", fmt.Errorf("devices: family id: %w", err)
	}
	return s.issueTokensTx(ctx, tx, deviceID, thumbprint, family.String(), s.now().UTC())
}

// AuthenticateRequest resolves the device actor for a request carrying
// "Authorization: DPoP <access token>" and a "DPoP" proof header. It verifies the
// proof (including ath), the token hash, expiry, revocation, device status and the
// key binding, then updates last_seen_at at most once per minute. It returns
// (nil, nil) when no DPoP authorization header is present. Revocation is checked on
// every request.
func (s *Service) AuthenticateRequest(r *http.Request) (*httpx.Actor, error) {
	auth := r.Header.Get("Authorization")
	if auth == "" {
		return nil, nil
	}
	const prefix = "DPoP "
	if !strings.HasPrefix(auth, prefix) {
		return nil, nil
	}
	if len(auth) == len(prefix) {
		return nil, httpx.Errorf(httpx.CodeUnauthenticated, "missing access token")
	}
	accessToken := strings.TrimSpace(auth[len(prefix):])
	proof := r.Header.Get("DPoP")
	if proof == "" {
		return nil, httpx.Errorf(httpx.CodeUnauthenticated, "missing DPoP proof header")
	}
	now := s.now().UTC()
	thumbprint, err := verifyProof(r.Context(), s.db, now, s.IatSkew, proof, r.Method, RequestURL(r, s.TrustProxy), accessToken)
	if err != nil {
		return nil, httpx.Errorf(httpx.CodeUnauthenticated, "invalid DPoP proof")
	}
	hash, err := validateTokenFormat(accessToken, AccessPrefix)
	if err != nil {
		return nil, err
	}
	var (
		deviceID     string
		thumb        string
		expiresAt    string
		revokedAt    *string
		deviceStatus string
	)
	err = s.db.QueryRowContext(r.Context(),
		`SELECT t.device_id, t.jwk_thumbprint, t.expires_at, t.revoked_at, d.status
		   FROM device_tokens t JOIN devices d ON d.id = t.device_id
		  WHERE t.token_hash = ? AND t.kind = 'access'`, hash,
	).Scan(&deviceID, &thumb, &expiresAt, &revokedAt, &deviceStatus)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, httpx.Errorf(httpx.CodeUnauthenticated, "invalid access token")
		}
		return nil, fmt.Errorf("devices: look up access token: %w", err)
	}
	if thumb != thumbprint {
		return nil, httpx.Errorf(httpx.CodeUnauthenticated, "access token key mismatch")
	}
	if revokedAt != nil {
		return nil, httpx.Errorf(httpx.CodeUnauthenticated, "access token revoked")
	}
	if deviceStatus != "active" {
		return nil, httpx.Errorf(httpx.CodeUnauthenticated, "device is not active")
	}
	exp, err := store.ParseTime(expiresAt)
	if err != nil {
		return nil, err
	}
	if !exp.After(now) {
		return nil, httpx.Errorf(httpx.CodeUnauthenticated, "access token expired")
	}
	s.touchLastSeen(r.Context(), deviceID, now)
	actor := &httpx.Actor{Kind: httpx.ActorDevice, ID: deviceID}
	actor.ClientIP = requestClientIP(r)
	return actor, nil
}

// touchLastSeen updates devices.last_seen_at, writing at most once per minute.
// Best effort: a failure here never blocks the request.
func (s *Service) touchLastSeen(ctx context.Context, deviceID string, now time.Time) {
	var last *string
	if err := s.db.QueryRowContext(ctx, `SELECT last_seen_at FROM devices WHERE id = ?`, deviceID).Scan(&last); err != nil {
		return
	}
	if last != nil {
		seen, err := store.ParseTime(*last)
		if err == nil && now.Sub(seen) < time.Minute {
			return
		}
	}
	_, _ = s.db.ExecContext(ctx, `UPDATE devices SET last_seen_at = ? WHERE id = ?`, store.FormatTime(now), deviceID)
}

// Revoke marks the device revoked and revokes all of its tokens. Idempotent.
func (s *Service) Revoke(ctx context.Context, id string) error {
	now := s.now().UTC()
	err := store.Tx(ctx, s.db, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx,
			`UPDATE devices SET status = 'revoked', revoked_at = ? WHERE id = ? AND status = 'active'`,
			store.FormatTime(now), id)
		if err != nil {
			return fmt.Errorf("devices: revoke: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			var exists bool
			err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM devices WHERE id = ?)`, id).Scan(&exists)
			if err != nil {
				return err
			}
			if !exists {
				return httpx.Errorf(httpx.CodeNotFound, "device not found")
			}
			// Already revoked: idempotent no-op.
			return nil
		}
		by := httpx.ActorFrom(ctx).ID
		if by == "" {
			by = "system"
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO grant_revocations (grant_id, app_id, device_id, capability, decision, constraints, expires_at, revoked_at, revoked_by) SELECT id, app_id, device_id, capability, decision, constraints, expires_at, ?, ? FROM grants WHERE device_id = ? AND revoked_at IS NULL`, store.FormatTime(now), by, id); err != nil {
			return fmt.Errorf("devices: record grant revocations: %w", err)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE grants SET revoked_at = ? WHERE device_id = ? AND revoked_at IS NULL`, store.FormatTime(now), id); err != nil {
			return fmt.Errorf("devices: revoke grants: %w", err)
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE device_tokens SET revoked_at = ? WHERE device_id = ? AND revoked_at IS NULL`,
			store.FormatTime(now), id); err != nil {
			return fmt.Errorf("devices: revoke tokens: %w", err)
		}
		// S-03 / spec "Audit administrative changes": device revocation is journalled in the same
		// transaction as the revocation itself, so an unaudited revocation cannot commit.
		if e := audit.AdminTx(ctx, s.db, s.now, tx, "device.revoke", id, audit.OK, map[string]any{
			"revokedBy": by, "cascade": "grants+tokens",
		}); e != nil {
			return e
		}
		return nil
	})
	return err
}

// List returns all devices ordered by creation time.
func (s *Service) List(ctx context.Context) ([]Device, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id, label, platform, jwk_thumbprint, runtime_version, features, status, created_at, last_seen_at, revoked_at
		   FROM devices ORDER BY created_at, id`)
	if err != nil {
		return nil, fmt.Errorf("devices: list: %w", err)
	}
	defer rows.Close()
	return scanDevices(rows)
}

// Get returns one device by id (NOT_FOUND problem when absent).
func (s *Service) Get(ctx context.Context, id string) (*Device, error) {
	row := s.db.QueryRowContext(ctx,
		`SELECT id, label, platform, jwk_thumbprint, runtime_version, features, status, created_at, last_seen_at, revoked_at
		   FROM devices WHERE id = ?`, id)
	d, err := scanDeviceRow(row)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, httpx.Errorf(httpx.CodeNotFound, "device not found")
		}
		return nil, fmt.Errorf("devices: get: %w", err)
	}
	return d, nil
}

type deviceScanner interface {
	Scan(dest ...any) error
}

func scanDevices(rows *sql.Rows) ([]Device, error) {
	var out []Device
	for rows.Next() {
		d, err := scanDevice(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func scanDeviceRow(row *sql.Row) (*Device, error) {
	d, err := scanDevice(row)
	if err != nil {
		return nil, err
	}
	return &d, nil
}

func scanDevice(row deviceScanner) (Device, error) {
	var (
		d        Device
		features string
		created  string
		lastSeen *string
		revoked  *string
	)
	if err := row.Scan(&d.ID, &d.Label, &d.Platform, &d.Thumbprint, &d.RuntimeVersion, &features, &d.Status, &created, &lastSeen, &revoked); err != nil {
		return Device{}, err
	}
	f := json.RawMessage(features)
	if !json.Valid(f) {
		return Device{}, fmt.Errorf("devices: features is not valid JSON")
	}
	d.Features = f
	var err error
	d.CreatedAt, err = store.ParseTime(created)
	if err != nil {
		return Device{}, err
	}
	if lastSeen != nil {
		t, err := store.ParseTime(*lastSeen)
		if err != nil {
			return Device{}, err
		}
		d.LastSeenAt = &t
	}
	if revoked != nil {
		t, err := store.ParseTime(*revoked)
		if err != nil {
			return Device{}, err
		}
		d.RevokedAt = &t
	}
	return d, nil
}

func requestClientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
