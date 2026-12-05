// Package vault implements the AEAD secret store (SEC-01): XChaCha20-Poly1305 encryption at rest,
// a versioned master key with rotation support, and per-secret versioning with revocation.
//
// Threat model reminder (SEC-01): the master key and the ciphertext live on the same host, so a root
// compromise of that host exposes both. Back up the master key separately from the database.
package vault

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/dbirks/smush/internal/httpx"
)

// MaxValueSize is the largest secret value accepted by Set (64 KiB).
const MaxValueSize = 64 << 10

// dbTimeLayout is the UTC, second-precision wire/DB time format used across the control plane.
const dbTimeLayout = "2006-01-02T15:04:05Z"

var secretNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,63}$`)

// Vault stores secrets encrypted under the instance master key.
type Vault struct {
	db   *sql.DB
	keys *keyRing
	now  func() time.Time
}

// Open loads (or bootstraps) the master key for dataDir and returns a ready vault.
func Open(db *sql.DB, dataDir string, now func() time.Time) (*Vault, error) {
	if db == nil {
		return nil, httpx.Errorf(httpx.CodeInternal, "vault: nil database")
	}
	if now == nil {
		now = time.Now
	}
	keys, err := newKeyRing(dataDir)
	if err != nil {
		return nil, err
	}
	// A committed rotation may precede the durable VERSION update. Its key was synced first.
	if keys.envPath == "" {
		var max sql.NullInt64
		if err := db.QueryRow(`SELECT MAX(key_version) FROM secrets`).Scan(&max); err != nil {
			return nil, err
		}
		if max.Valid && int(max.Int64) > keys.active {
			n := int(max.Int64)
			if _, err := keys.loadFile(keys.pathFor(n), n); err != nil {
				return nil, err
			}
			if err := keys.writeVersion(n); err != nil {
				return nil, err
			}
			keys.active = n
		}
	}
	return &Vault{db: db, keys: keys, now: now}, nil
}

// newID returns a UUIDv7 row id (ARCHITECTURE §3).
func newID() (string, error) {
	u, err := uuid.NewV7()
	if err != nil {
		return "", httpx.Errorf(httpx.CodeInternal, "vault: id generation failed")
	}
	return u.String(), nil
}

// aad binds a ciphertext to its row so a swapped or replayed blob fails to authenticate.
func aad(name string, version int) []byte {
	return []byte("secret:" + name + ":v" + strconv.Itoa(version))
}

// encrypt seals value under the current master key version as nonce||ciphertext.
func (v *Vault) encrypt(cv *keyVersion, name string, version int, value []byte) ([]byte, int, error) {
	nonce := make([]byte, cv.aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, 0, httpx.Errorf(httpx.CodeInternal, "vault: nonce generation failed")
	}
	ct := cv.aead.Seal(nonce, nonce, value, aad(name, version))
	return ct, cv.num, nil
}

// decrypt opens a stored record, verifying it belongs to (name, version) and was sealed with keyVersion.
func (v *Vault) decrypt(keyVersion int, name string, version int, blob []byte) ([]byte, error) {
	v.keys.mu.Lock()
	defer v.keys.mu.Unlock()
	return v.decryptLocked(keyVersion, name, version, blob)
}

func (v *Vault) decryptLocked(keyVersion int, name string, version int, blob []byte) ([]byte, error) {
	cv, err := v.keys.getLocked(keyVersion)
	if err != nil {
		var missing *ErrKeyMissing
		if errors.As(err, &missing) {
			return nil, err
		}
		return nil, httpx.Errorf(httpx.CodeInternal, "vault: master key version %d unavailable", keyVersion)
	}
	ns := cv.aead.NonceSize()
	if len(blob) < ns+cv.aead.Overhead() {
		return nil, httpx.Errorf(httpx.CodeInternal, "vault: secret %q record is corrupt", name)
	}
	plain, err := cv.aead.Open(nil, blob[:ns], blob[ns:], aad(name, version))
	if err != nil {
		return nil, httpx.Errorf(httpx.CodeInternal, "vault: secret %q v%d failed authentication (tampered or wrong master key)", name, version)
	}
	return plain, nil
}

// dbErr wraps a storage failure so the driver's cause survives into the error log (see
// httpx.WriteError) and so httpx.IsRetryableDBError can still see the lock case: a busy/locked
// driver error then answers 503 UNAVAILABLE + retryable instead of the non-retryable INTERNAL an
// inline httpx.Errorf(CodeInternal, "vault: … failed") fixes it to, since that drops err. Nothing
// else classifies here — store.MapError runs only inside internal/store, which vault does not
// import (RR35-008 keeps the same shape as internal/auth/auth.go's errInternal and
// internal/appdata/kv.go's dbErr) — so every other driver failure (constraints and the like)
// reaches the renderer as a plain error and answers 500 INTERNAL.
func dbErr(op string, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("vault: %s: %w", op, err)
}

// Set stores value as a new version of the named secret and returns that version.
// Names match ^[a-z0-9][a-z0-9_.-]{0,63}$; values are limited to 64 KiB.
func (v *Vault) Set(ctx context.Context, name string, value []byte) (int, error) {
	if !secretNameRe.MatchString(name) {
		return 0, httpx.Errorf(httpx.CodeInvalidArgument, "invalid secret name (must match %s)", secretNameRe.String())
	}
	if len(value) == 0 {
		return 0, httpx.Errorf(httpx.CodeInvalidArgument, "secret value must not be empty")
	}
	if len(value) > MaxValueSize {
		return 0, httpx.Errorf(httpx.CodeQuota, "secret value exceeds %d bytes", MaxValueSize)
	}
	v.keys.mu.Lock()
	defer v.keys.mu.Unlock()
	var maxVer sql.NullInt64
	if err := v.db.QueryRowContext(ctx, `SELECT MAX(version) FROM secrets WHERE name = ?`, name).Scan(&maxVer); err != nil {
		return 0, httpx.Errorf(httpx.CodeInternal, "vault: version lookup failed")
	}
	next := 1
	if maxVer.Valid {
		next = int(maxVer.Int64) + 1
	}
	cv := v.keys.current()
	blob, kv, err := v.encrypt(cv, name, next, value)
	if err != nil {
		return 0, httpx.Errorf(httpx.CodeInternal, "vault: encryption failed")
	}
	id, err := newID()
	if err != nil {
		return 0, err
	}
	_, err = v.db.ExecContext(ctx,
		`INSERT INTO secrets (id, name, version, ciphertext, key_version, created_at, revoked_at)
		 VALUES (?, ?, ?, ?, ?, ?, NULL)`,
		id, name, next, blob, kv, v.now().UTC().Format(dbTimeLayout))
	if err != nil {
		return 0, httpx.Errorf(httpx.CodeConflict, "vault: could not store secret %q", name)
	}
	return next, nil
}

// Revoke marks every version of the named secret revoked; resolution and listing then skip it.
func (v *Vault) Revoke(ctx context.Context, name string) error {
	res, err := v.db.ExecContext(ctx,
		`UPDATE secrets SET revoked_at = ? WHERE name = ? AND revoked_at IS NULL`,
		v.now().UTC().Format(dbTimeLayout), name)
	if err != nil {
		return dbErr("revoke", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return dbErr("revoke row count", err)
	}
	if n == 0 {
		return httpx.Errorf(httpx.CodeNotFound, "no active secret version named %q", name)
	}
	return nil
}

// SecretMeta is the public metadata of one secret; values are never part of it.
type SecretMeta struct {
	Name      string    `json:"name"`
	Version   int       `json:"version"`
	CreatedAt time.Time `json:"createdAt"`
	Revoked   bool      `json:"revoked"`
}

// List returns the latest version metadata of every non-revoked secret. It never returns values.
func (v *Vault) List(ctx context.Context) ([]SecretMeta, error) {
	rows, err := v.db.QueryContext(ctx,
		`SELECT s.name, s.version, s.created_at FROM secrets s
		 WHERE s.revoked_at IS NULL
		   AND s.version = (SELECT MAX(s2.version) FROM secrets s2 WHERE s2.name = s.name AND s2.revoked_at IS NULL)
		 ORDER BY s.name`)
	if err != nil {
		return nil, httpx.Errorf(httpx.CodeInternal, "vault: list failed")
	}
	defer rows.Close()
	out := []SecretMeta{}
	for rows.Next() {
		var (
			name, created string
			version       int
		)
		if err := rows.Scan(&name, &version, &created); err != nil {
			return nil, httpx.Errorf(httpx.CodeInternal, "vault: list failed")
		}
		ts, err := time.Parse(time.RFC3339, created)
		if err != nil {
			return nil, httpx.Errorf(httpx.CodeInternal, "vault: corrupt timestamp for secret %q", name)
		}
		out = append(out, SecretMeta{Name: name, Version: version, CreatedAt: ts.UTC(), Revoked: false})
	}
	if err := rows.Err(); err != nil {
		return nil, httpx.Errorf(httpx.CodeInternal, "vault: list failed")
	}
	return out, nil
}

// Resolve returns the plaintext of the latest non-revoked version of name, or a NOT_FOUND problem.
//
// Resolve is the only plaintext path: it must be called exclusively by in-process, server-side
// consumers — the connections broker, provider adapters and trusted backend services. It is not
// exposed over any HTTP route (there is no endpoint that returns a secret value) and its result
// must never be logged or handed to app JavaScript (SEC-01, AC-13).
func (v *Vault) Resolve(ctx context.Context, name string) ([]byte, error) {
	if !secretNameRe.MatchString(name) {
		return nil, httpx.Errorf(httpx.CodeNotFound, "secret %q not found", name)
	}
	var (
		blob       []byte
		version    int
		keyVersion int
	)
	err := v.db.QueryRowContext(ctx,
		`SELECT ciphertext, version, key_version FROM secrets
		 WHERE name = ? AND revoked_at IS NULL ORDER BY version DESC LIMIT 1`, name).
		Scan(&blob, &version, &keyVersion)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, httpx.Errorf(httpx.CodeNotFound, "secret %q not found", name)
	}
	if err != nil {
		return nil, httpx.Errorf(httpx.CodeInternal, "vault: lookup failed")
	}
	return v.decrypt(keyVersion, name, version, blob)
}

// Rotate creates master key version N+1 and re-encrypts every secret row with it in one transaction.
// Secret versions and plaintexts are unchanged; if the process dies mid-rotation the next call repeats
// safely (rows still sealed under the old key are decrypted with that key before re-sealing).
func (v *Vault) Rotate(ctx context.Context) error {
	v.keys.mu.Lock()
	defer v.keys.mu.Unlock()
	newKey, err := v.keys.rotate()
	if err != nil {
		return httpx.Errorf(httpx.CodeInternal, "vault: rotation unavailable: %v", err)
	}
	rows, err := v.db.QueryContext(ctx,
		`SELECT id, name, version, ciphertext, key_version FROM secrets ORDER BY name, version`)
	if err != nil {
		return httpx.Errorf(httpx.CodeInternal, "vault: rotation read failed")
	}
	type rec struct {
		id      string
		name    string
		version int
		keyVer  int
		plain   []byte
	}
	var recs []rec
	for rows.Next() {
		var r rec
		var blob []byte
		if err := rows.Scan(&r.id, &r.name, &r.version, &blob, &r.keyVer); err != nil {
			_ = rows.Close()
			return httpx.Errorf(httpx.CodeInternal, "vault: rotation read failed")
		}
		plain, err := v.decryptLocked(r.keyVer, r.name, r.version, blob)
		if err != nil {
			_ = rows.Close()
			return err
		}
		r.plain = plain
		recs = append(recs, r)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return httpx.Errorf(httpx.CodeInternal, "vault: rotation read failed")
	}
	_ = rows.Close()

	tx, err := v.db.BeginTx(ctx, nil)
	if err != nil {
		return httpx.Errorf(httpx.CodeInternal, "vault: rotation tx failed")
	}
	stmt, err := tx.PrepareContext(ctx, `UPDATE secrets SET ciphertext = ?, key_version = ? WHERE id = ?`)
	if err != nil {
		_ = tx.Rollback()
		return httpx.Errorf(httpx.CodeInternal, "vault: rotation tx failed")
	}
	defer stmt.Close()
	for i := range recs {
		if recs[i].keyVer == newKey.num {
			continue
		}
		blob, _, err := v.encrypt(newKey, recs[i].name, recs[i].version, recs[i].plain)
		if err != nil {
			_ = tx.Rollback()
			return httpx.Errorf(httpx.CodeInternal, "vault: rotation encryption failed")
		}
		if _, err := stmt.Exec(blob, newKey.num, recs[i].id); err != nil {
			_ = tx.Rollback()
			return httpx.Errorf(httpx.CodeInternal, "vault: rotation update failed")
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	// The key file is durable before the DB commit; startup completes this marker on interruption.
	if err := v.keys.writeVersion(newKey.num); err != nil {
		return err
	}
	v.keys.active = newKey.num
	return nil
}
