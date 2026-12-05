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

// maxTrustChain is the device-sync.v1.json cap on both trustRoot and
// trustRotations, and the bounded retention policy for the signing chain
// (M6-001):
//
//   - The wire response carries at most maxTrustChain keys: the active key
//     plus the maxTrustChain-1 most recently retired keys, and the rotation
//     statements linking that window (maxTrustChain-1 of them). Older rows
//     stay in the database while signed generations still reference them.
//   - A device whose pinned key has fallen out of the retained window (it
//     enrolled so long ago that every key it pins was superseded) can no
//     longer verify new releases and must re-enroll (A-03: rotation is
//     authorised by old-key-signed trust metadata "or explicit
//     re-enrollment"). The server cannot detect that per device (it stores
//     no pinned key); checkSyncCaps is the backstop that fails sync loudly
//     instead of ever emitting an over-cap response.
//
// Key files of retired keys are kept on disk: a retired key that signed a
// retained release may still be needed to verify it.
const maxTrustChain = 32

// KeyFileSuffix is the file extension of a signing key under the keys dir.
const KeyFileSuffix = ".ed25519"

const keyFileMode os.FileMode = 0o600

// Signer holds the deployment signing key (A-03): one Ed25519 key pair per key
// ID, private halves in files under keysDir (0600) and metadata in the
// signing_keys table. Keys are never generated inside an open transaction, so a
// Create that needs a key cannot deadlock on the key insert.
type Signer struct {
	db                  *sql.DB
	keysDir             string
	now                 func() time.Time
	mu                  sync.Mutex   // serialises key creation within this process
	afterRotationCommit func() error // test hook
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
	if _, _, err := s.create(ctx, nil); err != nil {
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

// chainFromActive returns the signing chain as key IDs, newest first: the
// active key followed by its rotation predecessors down to the root.
func (s *Signer) chainFromActive(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT key_id, rotated_from, status FROM signing_keys`)
	if err != nil {
		return nil, httpx.Errorf(httpx.CodeInternal, "signing keys: %v", err)
	}
	defer rows.Close()
	previous := make(map[string]string)
	active := ""
	for rows.Next() {
		var id, status string
		var from sql.NullString
		if err := rows.Scan(&id, &from, &status); err != nil {
			return nil, httpx.Errorf(httpx.CodeInternal, "signing keys: %v", err)
		}
		previous[id] = from.String
		if status == "active" {
			if active != "" {
				return nil, httpx.Errorf(httpx.CodeInternal, "multiple active signing keys")
			}
			active = id
		}
	}
	if err := rows.Err(); err != nil {
		return nil, httpx.Errorf(httpx.CodeInternal, "signing keys: %v", err)
	}
	var out []string
	seen := make(map[string]bool)
	for active != "" {
		if seen[active] {
			return nil, httpx.Errorf(httpx.CodeInternal, "broken signing key chain")
		}
		seen[active] = true
		out = append(out, active)
		active = previous[active]
	}
	return out, nil
}

// TrustRoot returns the keys a device may pin (A-03, M6-001): the retained
// window of the signing chain — the active key plus the maxTrustChain-1 most
// recently retired keys, in chronological order. A device whose pinned key has
// fallen out of the window must re-enroll.
func (s *Signer) TrustRoot(ctx context.Context) ([]TrustKey, error) {
	ids, err := s.chainFromActive(ctx)
	if err != nil {
		return nil, err
	}
	if len(ids) > maxTrustChain {
		ids = ids[:maxTrustChain]
	}
	out := make([]TrustKey, 0, len(ids))
	for i := len(ids) - 1; i >= 0; i-- {
		var k TrustKey
		if err := s.db.QueryRowContext(ctx,
			`SELECT key_id, public_key, status FROM signing_keys WHERE key_id = ?`, ids[i]).Scan(&k.KeyID, &k.PublicKey, &k.Status); err != nil {
			return nil, httpx.Errorf(httpx.CodeInternal, "signing keys: %v", err)
		}
		out = append(out, k)
	}
	return out, nil
}

// RotationStatement contains the exact canonical bytes signed by the previous key.
type RotationStatement struct {
	Statement json.RawMessage `json:"statement"`
	Signature string          `json:"signature"`
}

// MarshalJSON encodes the signed bytes as a JSON string, without changing them.
func (r RotationStatement) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		Statement string `json:"statement"`
		Signature string `json:"signature"`
	}{string(r.Statement), r.Signature})
}

// UnmarshalJSON also accepts rotation records written before the wire format used a string.
func (r *RotationStatement) UnmarshalJSON(data []byte) error {
	var v struct {
		Statement json.RawMessage `json:"statement"`
		Signature string          `json:"signature"`
	}
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	if len(v.Statement) > 0 && v.Statement[0] == '"' {
		var statement string
		if err := json.Unmarshal(v.Statement, &statement); err != nil {
			return err
		}
		r.Statement = json.RawMessage(statement)
	} else {
		r.Statement = v.Statement
	}
	r.Signature = v.Signature
	return nil
}

// RotationStatements returns the committed rotation chain in chronological order.
// Orphaned files from interrupted transactions are ignored.
// RotationStatements returns the old-key-signed statements (A-03) that let a
// device rotate its pin to the active key: the contiguous chain from the
// active key down to the oldest key of the retained trust window, in
// chronological order (M6-001: at most maxTrustChain-1 of them, each signed
// by a still-retained key).
func (s *Signer) RotationStatements(ctx context.Context) ([]RotationStatement, error) {
	ids, err := s.chainFromActive(ctx)
	if err != nil {
		return nil, err
	}
	w := len(ids)
	if w > maxTrustChain {
		w = maxTrustChain
	}
	// Emit statements for the newest w-1 keys: each links a retained key to
	// its predecessor, which is itself retained, so a pinned device can walk
	// the chain to the active key.
	if w < 2 {
		// No key yet, or only the first key: there is nothing to link, and make() with a
		// negative capacity would panic (device sync before the first key exists).
		return []RotationStatement{}, nil
	}
	chain := make([]RotationStatement, 0, w-1)
	for i := 0; i+1 < w; i++ {
		data, err := os.ReadFile(filepath.Join(s.keysDir, "rotations", ids[i]+".json"))
		if err != nil {
			return nil, httpx.Errorf(httpx.CodeInternal, "rotation statement %s: %v", ids[i], err)
		}
		var statement RotationStatement
		if err := json.Unmarshal(data, &statement); err != nil || len(statement.Statement) == 0 || statement.Signature == "" {
			return nil, httpx.Errorf(httpx.CodeInternal, "rotation statement %s: corrupt", ids[i])
		}
		chain = append(chain, statement)
	}
	for i, j := 0, len(chain)-1; i < j; i, j = i+1, j-1 {
		chain[i], chain[j] = chain[j], chain[i]
	}
	return chain, nil
}

// Rotate activates a new key and returns the old-key-signed rotation statement.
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
	_, statement, err := s.create(ctx, &old)
	if err != nil {
		return nil, "", err
	}
	return statement.Statement, statement.Signature, nil
}

// create writes the key and rotation proof before committing key activation.
func (s *Signer) create(ctx context.Context, old *keyHandle) (keyHandle, RotationStatement, error) {
	failed := func(format string, args ...any) (keyHandle, RotationStatement, error) {
		return keyHandle{}, RotationStatement{}, httpx.Errorf(httpx.CodeInternal, format, args...)
	}
	seed := make([]byte, ed25519.SeedSize)
	if _, err := rand.Read(seed); err != nil {
		return failed("key generation: %v", err)
	}
	priv := ed25519.NewKeyFromSeed(seed)
	pub := priv.Public().(ed25519.PublicKey)
	keyID := KeyID(pub)
	if err := s.writeKeyFile(keyID, priv); err != nil {
		return keyHandle{}, RotationStatement{}, err
	}
	createdAt := formatTime(s.now())
	var statement RotationStatement
	rotatedFrom := ""
	if old != nil {
		rotatedFrom = old.id
		canonical, err := canonicalValue(map[string]any{
			"type": RotationType, "newKeyId": keyID,
			"newPublicKey":  base64.StdEncoding.EncodeToString(pub),
			"previousKeyId": old.id, "notBefore": createdAt,
		})
		if err != nil {
			return keyHandle{}, RotationStatement{}, err
		}
		statement = RotationStatement{Statement: canonical, Signature: old.sign(canonical)}
		data, err := json.Marshal(statement)
		if err != nil {
			return failed("rotation statement: %v", err)
		}
		if err := writeDurableFile(filepath.Join(s.keysDir, "rotations"), keyID+".json", data); err != nil {
			return failed("rotation statement: %v", err)
		}
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return failed("signing keys: %v", err)
	}
	defer func() { _ = tx.Rollback() }()
	if old != nil {
		result, err := tx.ExecContext(ctx, `UPDATE signing_keys SET status = 'retired' WHERE key_id = ? AND status = 'active'`, rotatedFrom)
		if err != nil {
			return failed("signing keys: %v", err)
		}
		n, err := result.RowsAffected()
		if err != nil || n != 1 {
			return failed("signing key is no longer active")
		}
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO signing_keys (key_id, public_key, private_ref, status, created_at, rotated_from)
		 VALUES (?, ?, ?, 'active', ?, NULLIF(?, ''))`,
		keyID, base64.StdEncoding.EncodeToString(pub), s.privateRef(keyID), createdAt, rotatedFrom); err != nil {
		return failed("signing keys: %v", err)
	}
	if err := tx.Commit(); err != nil {
		return failed("signing keys: %v", err)
	}
	if old != nil && s.afterRotationCommit != nil {
		if err := s.afterRotationCommit(); err != nil {
			return keyHandle{}, RotationStatement{}, err
		}
	}
	return keyHandle{id: keyID, pub: pub, priv: priv}, statement, nil
}

// pruneRetired retires the oldest root keys until the chain fits the wire cap
// (M6-001). It runs inside the activation transaction, so a crash cannot leave
// an over-cap committed state. It returns the rotation-statement files the
// caller removes after the commit: the statement that linked a pruned root to
// its successor is no longer verifiable once the signing key is gone.
// writeDurableFile syncs the file and its directory before the database commit.
func writeDurableFile(dir, name string, data []byte) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	// Persist creation of the directory itself as well as its contents.
	parent, err := os.Open(filepath.Dir(dir))
	if err != nil {
		return err
	}
	err = parent.Sync()
	if closeErr := parent.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(dir, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, keyFileMode)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	err = d.Sync()
	if closeErr := d.Close(); err == nil {
		err = closeErr
	}
	return err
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
	if err := os.MkdirAll(filepath.Dir(s.keysDir), 0o700); err != nil {
		return httpx.Errorf(httpx.CodeInternal, "keys dir: %v", err)
	}
	if err := writeDurableFile(s.keysDir, keyID+KeyFileSuffix, append([]byte(base64.StdEncoding.EncodeToString(priv)), '\n')); err != nil {
		return httpx.Errorf(httpx.CodeInternal, "signing key file: %v", err)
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
