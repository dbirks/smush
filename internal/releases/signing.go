package releases

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/dbirks/smush/internal/httpx"
)

// RotationType is the "type" of a key-rotation statement (A-03: rotation is
// authorised by the old key, never by trust-on-first-use).
const RotationType = "smush.key-rotation"

// KeyFileSuffix is the file extension of a signing key under the keys dir.
const KeyFileSuffix = ".ed25519"

const keyFileMode os.FileMode = 0o600

// Signer holds the deployment signing key (A-03): one Ed25519 key pair per key
// ID, private halves in files under keysDir (0600) and metadata in the
// signing_keys table. Keys are never generated inside an open transaction, so a
// Create that needs a key cannot deadlock on the key insert.
type Signer struct {
	db      *sql.DB
	keysDir string
	now     func() time.Time
	mu      sync.Mutex // serialises key creation within this process
}

// NewSigner returns a Signer storing key files under keysDir.
func NewSigner(db *sql.DB, keysDir string, now func() time.Time) *Signer {
	if now == nil {
		now = time.Now
	}
	return &Signer{db: db, keysDir: keysDir, now: now}
}

// KeyID returns base64url(no padding) of the first 16 bytes of sha256(pub).
func KeyID(pub ed25519.PublicKey) string {
	sum := sha256.Sum256(pub)
	return base64.RawURLEncoding.EncodeToString(sum[:16])
}

// EnsureKey returns the active signing key ID and public key, creating a key on
// first use.
func (s *Signer) EnsureKey(ctx context.Context) (string, ed25519.PublicKey, error) {
	h, err := s.ensure(ctx)
	if err != nil {
		return "", nil, err
	}
	return h.id, h.pub, nil
}

// keyHandle is a loaded signing key. Holding it lets callers sign inside a
// transaction without issuing further queries.
type keyHandle struct {
	id   string
	pub  ed25519.PublicKey
	priv ed25519.PrivateKey
}

func (h keyHandle) sign(canonical []byte) string {
	return base64.StdEncoding.EncodeToString(ed25519.Sign(h.priv, canonical))
}

// ensure returns the active key, creating one when the server has none yet.
func (s *Signer) ensure(ctx context.Context) (keyHandle, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	h, err := s.active(ctx)
	if err == nil {
		return h, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return keyHandle{}, err
	}
	if _, err := s.create(ctx, ""); err != nil {
		return keyHandle{}, err
	}
	return s.active(ctx)
}

// Sign returns the base64 (std, padded) Ed25519 signature over the canonical
// manifest bytes and the key ID that produced it.
func (s *Signer) Sign(ctx context.Context, canonical []byte) (string, string, error) {
	h, err := s.active(ctx)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", "", httpx.Errorf(httpx.CodeInternal, "no active signing key; call EnsureKey first")
		}
		return "", "", err
	}
	return h.sign(canonical), h.id, nil
}

// ActiveKeyID returns the current active signing key ID.
func (s *Signer) ActiveKeyID(ctx context.Context) (string, error) {
	h, err := s.active(ctx)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", httpx.Errorf(httpx.CodeInternal, "no active signing key; call EnsureKey first")
		}
		return "", err
	}
	return h.id, nil
}

// TrustRoot returns every key a device may pin: the active key plus retired
// ones, so cached releases stay verifiable across rotation.
func (s *Signer) TrustRoot(ctx context.Context) ([]TrustKey, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT key_id, public_key, status FROM signing_keys ORDER BY created_at, key_id`)
	if err != nil {
		return nil, httpx.Errorf(httpx.CodeInternal, "signing keys: %v", err)
	}
	defer rows.Close()
	var out []TrustKey
	for rows.Next() {
		var k TrustKey
		if err := rows.Scan(&k.KeyID, &k.PublicKey, &k.Status); err != nil {
			return nil, httpx.Errorf(httpx.CodeInternal, "signing keys: %v", err)
		}
		out = append(out, k)
	}
	if err := rows.Err(); err != nil {
		return nil, httpx.Errorf(httpx.CodeInternal, "signing keys: %v", err)
	}
	return out, nil
}

// Rotate creates a new active key, retires the previous one, and returns the
// rotation statement (canonical bytes) signed by the OLD key. Devices holding
// the old pin accept the new key; everyone else must re-enroll (A-03).
func (s *Signer) Rotate(ctx context.Context) ([]byte, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	old, err := s.active(ctx)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, "", httpx.Errorf(httpx.CodeConflict, "no active signing key to rotate")
	}
	if err != nil {
		return nil, "", err
	}
	neu, err := s.create(ctx, old.id)
	if err != nil {
		return nil, "", err
	}
	statement, err := canonicalValue(map[string]any{
		"type":          RotationType,
		"newKeyId":      neu.id,
		"newPublicKey":  base64.StdEncoding.EncodeToString(neu.pub),
		"previousKeyId": old.id,
		"at":            formatTime(s.now()),
	})
	if err != nil {
		return nil, "", err
	}
	return statement, old.sign(statement), nil
}

// create inserts a fresh key pair and returns it. rotatedFrom is the ID of the
// key being retired when rotating, "" on first use.
func (s *Signer) create(ctx context.Context, rotatedFrom string) (keyHandle, error) {
	failed := func(format string, args ...any) (keyHandle, error) {
		return keyHandle{}, httpx.Errorf(httpx.CodeInternal, format, args...)
	}
	seed := make([]byte, ed25519.SeedSize)
	if _, err := rand.Read(seed); err != nil {
		return failed("key generation: %v", err)
	}
	priv := ed25519.NewKeyFromSeed(seed)
	pub := priv.Public().(ed25519.PublicKey)
	keyID := KeyID(pub)
	if err := s.writeKeyFile(keyID, priv); err != nil {
		return keyHandle{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return failed("signing keys: %v", err)
	}
	defer func() { _ = tx.Rollback() }()
	if rotatedFrom != "" {
		if _, err := tx.ExecContext(ctx, `UPDATE signing_keys SET status = 'retired' WHERE key_id = ?`, rotatedFrom); err != nil {
			return failed("signing keys: %v", err)
		}
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO signing_keys (key_id, public_key, private_ref, status, created_at, rotated_from)
		 VALUES (?, ?, ?, 'active', ?, NULLIF(?, ''))`,
		keyID, base64.StdEncoding.EncodeToString(pub), s.privateRef(keyID), formatTime(s.now()), rotatedFrom); err != nil {
		return failed("signing keys: %v", err)
	}
	if err := tx.Commit(); err != nil {
		return failed("signing keys: %v", err)
	}
	return s.activeByID(ctx, keyID)
}

// active returns the newest active key with its private half loaded.
func (s *Signer) active(ctx context.Context) (keyHandle, error) {
	var keyID string
	err := s.db.QueryRowContext(ctx,
		`SELECT key_id FROM signing_keys WHERE status = 'active'
		   ORDER BY created_at DESC, key_id DESC LIMIT 1`).Scan(&keyID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return keyHandle{}, sql.ErrNoRows
		}
		return keyHandle{}, httpx.Errorf(httpx.CodeInternal, "signing keys: %v", err)
	}
	return s.activeByID(ctx, keyID)
}

// activeByID loads and checks the key pair recorded for keyID.
func (s *Signer) activeByID(ctx context.Context, keyID string) (keyHandle, error) {
	var pubB64, status string
	if err := s.db.QueryRowContext(ctx,
		`SELECT public_key, status FROM signing_keys WHERE key_id = ?`, keyID).Scan(&pubB64, &status); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return keyHandle{}, httpx.Errorf(httpx.CodeNotFound, "signing key %s: not found", keyID)
		}
		return keyHandle{}, httpx.Errorf(httpx.CodeInternal, "signing keys: %v", err)
	}
	priv, err := s.readKeyFile(keyID)
	if err != nil {
		return keyHandle{}, err
	}
	want, err := base64.StdEncoding.DecodeString(pubB64)
	if err != nil || len(want) != ed25519.PublicKeySize {
		return keyHandle{}, httpx.Errorf(httpx.CodeInternal, "signing key %s: corrupt public_key column", keyID)
	}
	if !ed25519.PublicKey(want).Equal(priv.Public()) {
		return keyHandle{}, httpx.Errorf(httpx.CodeInternal, "signing key %s: file does not match signing_keys row", keyID)
	}
	return keyHandle{id: keyID, pub: ed25519.PublicKey(want), priv: priv}, nil
}

// keyPath is the file holding the key pair for keyID.
func (s *Signer) keyPath(keyID string) string {
	return filepath.Join(s.keysDir, keyID+KeyFileSuffix)
}

// privateRef is the key file path as recorded in signing_keys.private_ref:
// relative to the parent of the keys directory, which is normally the data dir.
func (s *Signer) privateRef(keyID string) string {
	file := s.keyPath(keyID)
	if rel, err := filepath.Rel(filepath.Dir(s.keysDir), file); err == nil && !strings.HasPrefix(rel, "..") {
		return filepath.ToSlash(rel)
	}
	return filepath.Base(file)
}

func (s *Signer) writeKeyFile(keyID string, priv ed25519.PrivateKey) error {
	if err := os.MkdirAll(s.keysDir, 0o700); err != nil {
		return httpx.Errorf(httpx.CodeInternal, "keys dir: %v", err)
	}
	path := s.keyPath(keyID)
	if err := os.WriteFile(path, append([]byte(base64.StdEncoding.EncodeToString(priv)), '\n'), keyFileMode); err != nil {
		return httpx.Errorf(httpx.CodeInternal, "signing key file: %v", err)
	}
	if err := os.Chmod(path, keyFileMode); err != nil { // WriteFile keeps an existing file's mode
		return httpx.Errorf(httpx.CodeInternal, "signing key file mode: %v", err)
	}
	return nil
}

// readKeyFile loads a key pair from its 0600 file: base64 of the raw 64-byte
// private key plus a trailing newline.
func (s *Signer) readKeyFile(keyID string) (ed25519.PrivateKey, error) {
	b, err := os.ReadFile(s.keyPath(keyID))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, httpx.Errorf(httpx.CodeInternal, "signing key %s: key file missing", keyID)
		}
		return nil, httpx.Errorf(httpx.CodeInternal, "signing key %s: %v", keyID, err)
	}
	if fi, err := os.Stat(s.keyPath(keyID)); err == nil && fi.Mode().Perm()&0o077 != 0 {
		return nil, httpx.Errorf(httpx.CodeInternal, "signing key %s: key file mode %o is group/world readable", keyID, fi.Mode().Perm())
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(b)))
	if err != nil || len(raw) != ed25519.PrivateKeySize {
		return nil, httpx.Errorf(httpx.CodeInternal, "signing key %s: corrupt key file", keyID)
	}
	return ed25519.NewKeyFromSeed(raw[:ed25519.SeedSize]), nil
}

// Verify is the device-side check (A-03), mirrored later by Swift/Kotlin/TS:
// the Ed25519 signature is verified over the exact manifest text bytes with the
// pinned key for keyID BEFORE the manifest is parsed; only then is the manifest
// decoded strictly (unknown fields rejected) and validated.
func Verify(sr SignedRelease, trusted map[string]ed25519.PublicKey) (*Manifest, error) {
	if sr.Alg != Alg {
		return nil, httpx.Errorf(httpx.CodeInvalidArgument, "unsupported signature algorithm %q, expected %q", sr.Alg, Alg)
	}
	pub, ok := trusted[sr.KeyID]
	if !ok || len(pub) != ed25519.PublicKeySize {
		return nil, httpx.Errorf(httpx.CodeUnauthenticated, "unknown signing key %q", sr.KeyID)
	}
	sig, err := base64.StdEncoding.DecodeString(sr.Signature)
	if err != nil {
		return nil, httpx.Errorf(httpx.CodeInvalidArgument, "signature is not base64: %v", err)
	}
	if len(sr.Manifest) == 0 {
		return nil, httpx.Errorf(httpx.CodeInvalidArgument, "empty manifest")
	}
	if !ed25519.Verify(pub, []byte(sr.Manifest), sig) {
		return nil, httpx.Errorf(httpx.CodeUnauthenticated, "signature verification failed for key %q", sr.KeyID)
	}
	dec := json.NewDecoder(strings.NewReader(sr.Manifest))
	dec.DisallowUnknownFields()
	var m Manifest
	if err := dec.Decode(&m); err != nil {
		return nil, httpx.Errorf(httpx.CodeInvalidArgument, "manifest: %v", err)
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return nil, httpx.Errorf(httpx.CodeInvalidArgument, "manifest: trailing data after JSON value")
	}
	if err := ValidateManifest(&m); err != nil {
		return nil, err
	}
	return &m, nil
}

// ParseSignedRelease decodes the signed-release envelope only (no trust
// decisions); devices pass the result to Verify.
func ParseSignedRelease(b []byte) (SignedRelease, error) {
	var sr SignedRelease
	if err := json.Unmarshal(b, &sr); err != nil {
		return sr, httpx.Errorf(httpx.CodeInvalidArgument, "signed release: %v", err)
	}
	return sr, nil
}

func formatTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339)
}
