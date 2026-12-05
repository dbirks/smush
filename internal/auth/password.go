package auth

import (
	"context"
	"database/sql"
	"encoding/base64"
	"fmt"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/argon2"

	"github.com/dbirks/smush/internal/audit"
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
	return phcEncode(salt, dk), nil
}

// phcEncode renders salt/dk as an Argon2id PHC string with the package's fixed parameters, so
// every hash produced here verifies at the same cost as a stored password hash.
func phcEncode(salt, dk []byte) string {
	return fmt.Sprintf("$argon2id$v=19$m=%d,t=%d,p=%d$%s$%s",
		argonMemory, argonTime, argonThreads,
		base64.StdEncoding.EncodeToString(salt),
		base64.StdEncoding.EncodeToString(dk))
}

// dummyPassword is the password behind the constant-work hash below. It is not a credential:
// Login discards the result of verifying against it (see Service.Login).
const dummyPassword = "smush-dummy-login-constant-work-password"

// dummySalt is fixed so the constant-work hash is reproducible within a process. It guards no
// secret and is not a security parameter.
var dummySalt = [argonSaltLen]byte{
	0x73, 0x6d, 0x75, 0x73, 0x68, 0x2d, 0x64, 0x75,
	0x6d, 0x6d, 0x79, 0x2d, 0x73, 0x61, 0x6c, 0x74,
}

// dummyHashOnce computes the constant-work PHC hash lazily, exactly once per process, so a
// rejected login for a nonexistent username costs one Argon2id verification like any other.
var dummyHashOnce = sync.OnceValue(func() string {
	dk := argon2.IDKey([]byte(dummyPassword), dummySalt[:], argonTime, argonMemory, argonThreads, argonKeyLen)
	return phcEncode(dummySalt[:], dk)
})

// dummyHash returns a fixed Argon2id PHC hash with the same parameters as real hashes
// ($argon2id$v=19$m=65536,t=3,p=2, 16-byte salt, 32-byte key), computed once lazily.
func dummyHash() string { return dummyHashOnce() }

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
	// RR40-004: the UPDATE, the id lookup and the trail row are one transaction, so a credential
	// change cannot be permanent with nothing in the trail (which is what the previous
	// `AdminTx(…, nil, …)` spelling hid: a nil tx is exactly a post-commit Record).
	return store.Tx(ctx, s.db, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx,
			`UPDATE administrators SET password_hash = ?, updated_at = ? WHERE username = ?`,
			phc, s.nowTS(), username)
		if err != nil {
			return errInternal("set password", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return errInternal("set password", err)
		}
		if n == 0 {
			// The username is deliberately not echoed: this error is a *httpx.Problem and could
			// surface verbatim in an HTTP response body, where leaking the queried administrator
			// name would enable user enumeration. The CLI (smush admin set-password) prompts for
			// the username itself, so it loses nothing from the generic message.
			return httpx.Errorf(httpx.CodeNotFound, "administrator not found")
		}
		var adminID string
		if err := tx.QueryRowContext(ctx, `SELECT id FROM administrators WHERE username = ?`, username).Scan(&adminID); err != nil {
			return errInternal("lookup admin for audit", err)
		}
		// S-03 / spec:181: a credential change is an administrative change. The new password (and the
		// PHC hash of it) never reaches the trail; only the fact and the operator do.
		return audit.AdminTx(ctx, s.db, s.now, tx, "admin.password", adminID, audit.OK, map[string]any{
			"username": username,
		})
	})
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
