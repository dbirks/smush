package auth

import (
	"context"
	"database/sql"
	"encoding/base64"
	"fmt"
	"strings"
	"time"

	"golang.org/x/crypto/argon2"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/store"
)

// Argon2id parameters (S-03): 64 MiB, 3 passes, parallelism 2, 16-byte salt, 32-byte key.
const (
	argonMemory  = 64 * 1024 // KiB
	argonTime    = 3
	argonThreads = 2
	argonKeyLen  = 32
	argonSaltLen = 16
)

// HashPassword returns the PHC-format Argon2id hash of pw:
// $argon2id$v=19$m=65536,t=3,p=2$<salt b64>$<hash b64> (standard base64, no padding).
func HashPassword(pw string) (string, error) {
	salt, err := randomBytes(argonSaltLen)
	if err != nil {
		return "", err
	}
	dk := argon2.IDKey([]byte(pw), salt, argonTime, argonMemory, argonThreads, argonKeyLen)
	return fmt.Sprintf("$argon2id$v=19$m=%d,t=%d,p=%d$%s$%s",
		argonMemory, argonTime, argonThreads,
		base64.StdEncoding.EncodeToString(salt),
		base64.StdEncoding.EncodeToString(dk)), nil
}

// VerifyPassword reports whether pw matches an Argon2id PHC hash, in constant time.
func VerifyPassword(hash, pw string) bool {
	parts := strings.Split(hash, "$")
	// ["", "argon2id", "v=19", "m=...,t=...,p=...", salt, digest]
	if len(parts) != 6 || parts[0] != "" || parts[1] != "argon2id" || parts[2] != "v=19" {
		return false
	}
	var m, t, p uint32
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &m, &t, &p); err != nil || m == 0 || t == 0 || p == 0 {
		return false
	}
	salt, err := base64.StdEncoding.DecodeString(parts[4])
	if err != nil || len(salt) == 0 {
		return false
	}
	want, err := base64.StdEncoding.DecodeString(parts[5])
	if err != nil || len(want) == 0 {
		return false
	}
	dk := argon2.IDKey([]byte(pw), salt, t, m, uint8(p), uint32(len(want)))
	return subtleEqual(dk, want)
}

// SetPassword stores an Argon2id hash for username (an administrator must exist; bootstrap
// creates it with a NULL hash). The password must be at least MinPasswordLength long.
func (s *Service) SetPassword(ctx context.Context, username, pw string) error {
	if len([]byte(pw)) < MinPasswordLength {
		return httpx.Errorf(httpx.CodeInvalidArgument, "password must be at least %d characters", MinPasswordLength)
	}
	phc, err := HashPassword(pw)
	if err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx,
		`UPDATE administrators SET password_hash = ?, updated_at = ? WHERE username = ?`,
		phc, s.nowTS(), username)
	if err != nil {
		return errInternal("set password", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return httpx.Errorf(httpx.CodeNotFound, "administrator %q not found", username)
	}
	return nil
}

// passwordHashOf returns the stored PHC hash for username ("" when the admin has none).
func (s *Service) passwordHashOf(ctx context.Context, username string) (id, hash string, err error) {
	var h sql.NullString
	err = s.db.QueryRowContext(ctx,
		`SELECT id, password_hash FROM administrators WHERE username = ?`, username).Scan(&id, &h)
	if err == sql.ErrNoRows {
		return "", "", sql.ErrNoRows
	}
	if err != nil {
		return "", "", errInternal("lookup admin", err)
	}
	return id, h.String, nil
}

func parseTimeOrZero(s string) time.Time {
	t, err := store.ParseTime(s)
	if err != nil {
		return time.Time{}
	}
	return t
}
