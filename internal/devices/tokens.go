package devices

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/store"
)

// Token formats and lifetimes (A-02: short-lived access, rotating refresh).
const (
	// AccessPrefix identifies opaque access tokens.
	AccessPrefix = "smush_dat_"
	// RefreshPrefix identifies opaque refresh tokens.
	RefreshPrefix = "smush_drt_"

	// AccessTTL is the access token lifetime (15 minutes).
	AccessTTL = 15 * time.Minute
	// RefreshTTL is the refresh token lifetime (30 days).
	RefreshTTL = 30 * 24 * time.Hour

	// tokenExpirySeconds is the access token lifetime in seconds for wire responses.
	tokenExpirySeconds = int(AccessTTL / time.Second)
)

// generateToken returns a new opaque token (prefix + 32 random bytes base64url) and
// its sha256 hex hash, which is what gets stored (never the token itself).
func generateToken(prefix string) (token, hash string, err error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", "", fmt.Errorf("devices: generate token: %w", err)
	}
	token = prefix + base64.RawURLEncoding.EncodeToString(b[:])
	return token, tokenHash(token), nil
}

func tokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// validateTokenFormat checks the token shape and returns its storage hash.
func validateTokenFormat(token, prefix string) (string, error) {
	if !strings.HasPrefix(token, prefix) {
		return "", httpx.Errorf(httpx.CodeUnauthenticated, "malformed token")
	}
	body, err := base64.RawURLEncoding.DecodeString(token[len(prefix):])
	if err != nil || len(body) != 32 {
		return "", httpx.Errorf(httpx.CodeUnauthenticated, "malformed token")
	}
	return tokenHash(token), nil
}

// refreshLookupSQL fetches a refresh token joined with its device status.
const refreshLookupSQL = `SELECT t.id, t.device_id, t.family_id, t.jwk_thumbprint, t.used_at, t.revoked_at, t.expires_at, d.status
   FROM device_tokens t JOIN devices d ON d.id = t.device_id
  WHERE t.token_hash = ? AND t.kind = 'refresh'`

// refreshTokenRow is one device_tokens refresh row joined with its device.
type refreshTokenRow struct {
	id           string
	deviceID     string
	familyID     string
	thumbprint   string
	usedAt       *string
	revokedAt    *string
	expiresAt    string
	deviceStatus string
}

// checkRefreshToken is the read-only authentication step of the refresh route
// (M3-001): it looks the refresh token up by hash and validates its binding to
// the proof key, the device status, revocation and expiry BEFORE the proof's
// jti is admitted to the replay store, so an invalid token writes nothing to
// the replay store. One bounded exception: a token already marked used is a
// rotation-family reuse — the whole family is revoked (A-02 reuse detection)
// before the error is returned.
func (s *Service) checkRefreshToken(ctx context.Context, hash, proofThumbprint string) error {
	now := s.now().UTC()
	var row refreshTokenRow
	err := s.db.QueryRowContext(ctx, refreshLookupSQL, hash).Scan(
		&row.id, &row.deviceID, &row.familyID, &row.thumbprint, &row.usedAt, &row.revokedAt, &row.expiresAt, &row.deviceStatus)
	if errors.Is(err, sql.ErrNoRows) {
		return httpx.Errorf(httpx.CodeUnauthenticated, "invalid refresh token")
	}
	if err != nil {
		return fmt.Errorf("devices: look up refresh token: %w", err)
	}
	// Key-bound: the proof must be signed by the key the token was issued to.
	if row.thumbprint != proofThumbprint {
		return httpx.Errorf(httpx.CodeUnauthenticated, "refresh token key mismatch")
	}
	if row.deviceStatus != "active" {
		return httpx.Errorf(httpx.CodeUnauthenticated, "device is not active")
	}
	if row.revokedAt != nil {
		return httpx.Errorf(httpx.CodeUnauthenticated, "refresh token revoked")
	}
	if row.usedAt != nil {
		if _, err := s.db.ExecContext(ctx,
			`UPDATE device_tokens SET revoked_at = ? WHERE family_id = ? AND revoked_at IS NULL`,
			store.FormatTime(now), row.familyID); err != nil {
			return fmt.Errorf("devices: revoke token family: %w", err)
		}
		return httpx.Errorf(httpx.CodeUnauthenticated, "refresh token reuse detected")
	}
	exp, err := store.ParseTime(row.expiresAt)
	if err != nil {
		return err
	}
	if !exp.After(now) {
		return httpx.Errorf(httpx.CodeUnauthenticated, "refresh token expired")
	}
	return nil
}

// RotateRefresh exchanges a valid refresh token for a fresh access/refresh pair
// (rotation, A-02). The previous refresh token is marked used; reusing a used refresh
// token revokes the whole rotation family (token family reuse detection).
func (s *Service) RotateRefresh(ctx context.Context, proofThumbprint, refreshToken string) (access, refresh string, err error) {
	now := s.now().UTC()
	hash, err := validateTokenFormat(refreshToken, RefreshPrefix)
	if err != nil {
		return "", "", err
	}
	if proofThumbprint == "" {
		return "", "", httpx.Errorf(httpx.CodeUnauthenticated, "missing key binding")
	}
	var row refreshTokenRow
	reused := false
	err = store.Tx(ctx, s.db, func(tx *sql.Tx) error {
		err := tx.QueryRowContext(ctx, refreshLookupSQL, hash).Scan(
			&row.id, &row.deviceID, &row.familyID, &row.thumbprint, &row.usedAt, &row.revokedAt, &row.expiresAt, &row.deviceStatus)
		if errors.Is(err, sql.ErrNoRows) {
			return httpx.Errorf(httpx.CodeUnauthenticated, "invalid refresh token")
		}
		if err != nil {
			return fmt.Errorf("devices: look up refresh token: %w", err)
		}
		// Key-bound: the proof must be signed by the key the token was issued to.
		if row.thumbprint != proofThumbprint {
			return httpx.Errorf(httpx.CodeUnauthenticated, "refresh token key mismatch")
		}
		if row.deviceStatus != "active" {
			return httpx.Errorf(httpx.CodeUnauthenticated, "device is not active")
		}
		if row.revokedAt != nil {
			return httpx.Errorf(httpx.CodeUnauthenticated, "refresh token revoked")
		}
		// Reuse of an already-used refresh token: revoke the whole family.
		if row.usedAt != nil {
			if _, err := tx.ExecContext(ctx,
				`UPDATE device_tokens SET revoked_at = ? WHERE family_id = ? AND revoked_at IS NULL`,
				store.FormatTime(now), row.familyID); err != nil {
				return fmt.Errorf("devices: revoke token family: %w", err)
			}
			reused = true
			return nil
		}
		exp, err := store.ParseTime(row.expiresAt)
		if err != nil {
			return err
		}
		if !exp.After(now) {
			return httpx.Errorf(httpx.CodeUnauthenticated, "refresh token expired")
		}
		if _, err := tx.ExecContext(ctx, `UPDATE device_tokens SET used_at = ? WHERE id = ?`,
			store.FormatTime(now), row.id); err != nil {
			return fmt.Errorf("devices: mark refresh token used: %w", err)
		}
		if access, refresh, err = s.issueTokensTx(ctx, tx, row.deviceID, row.thumbprint, row.familyID, now); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return "", "", err
	}
	if reused {
		return "", "", httpx.Errorf(httpx.CodeUnauthenticated, "refresh token reuse detected")
	}
	return access, refresh, nil
}

// issueTokensTx inserts a new access/refresh pair for deviceID under familyID and
// returns the raw tokens. The caller must hold the transaction.
func (s *Service) issueTokensTx(ctx context.Context, tx *sql.Tx, deviceID, thumbprint, familyID string, now time.Time) (string, string, error) {
	access, accessHash, err := generateToken(AccessPrefix)
	if err != nil {
		return "", "", err
	}
	refresh, refreshHash, err := generateToken(RefreshPrefix)
	if err != nil {
		return "", "", err
	}
	for _, t := range []struct {
		kind, hash string
		ttl        time.Duration
	}{
		{"access", accessHash, AccessTTL},
		{"refresh", refreshHash, RefreshTTL},
	} {
		id, err := uuid.NewV7()
		if err != nil {
			return "", "", fmt.Errorf("devices: token id: %w", err)
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO device_tokens (id, device_id, kind, token_hash, family_id, jwk_thumbprint, created_at, expires_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			id.String(), deviceID, t.kind, t.hash, familyID, thumbprint,
			store.FormatTime(now), store.FormatTime(now.Add(t.ttl))); err != nil {
			return "", "", fmt.Errorf("devices: insert token: %w", err)
		}
	}
	return access, refresh, nil
}
