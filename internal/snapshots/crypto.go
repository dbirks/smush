package snapshots

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/crypto/chacha20poly1305"
	"golang.org/x/crypto/hkdf"

	"github.com/dbirks/smush/internal/httpx"
)

// backupInfo is the HKDF-SHA256 domain separator for backup keys (G-03): the vault master key is
// never used directly, so a backup key can never be confused with a secret-store key.
const backupInfo = "smush-backup-v1"

const (
	magic       = "SMUSHBK"
	envVersion  = byte(1)
	envFlagEnc  = byte(1) // the only transform today: XChaCha20-Poly1305
	saltSize    = 16
	nonceSize   = 24
	keyIDMax    = 64
	keySize     = 32
	masterKeyEn = "SMUSH_MASTER_KEY_FILE"
)

// KeySource supplies the master key material that backup keys are derived from. The vault master key
// is the intended source.
type KeySource interface {
	// CurrentKey returns the active key id and its raw 32-byte master key.
	CurrentKey(ctx context.Context) (id string, key []byte, err error)
	// KeyByID returns the master key for a key id used by an existing export.
	KeyByID(ctx context.Context, id string) ([]byte, error)
}

// FileKeySource reads a base64-encoded 32-byte master key from a file, re-reading it on every use so
// replacing the file takes effect without a restart. It is the adapter for the vault master key file
// (<dataDir>/keys/master.key) and for a key restored from the offline key backup.
type FileKeySource struct {
	path string
	id   string
}

// NewFileKeySource returns a source reading path under keyID ("master" when empty).
func NewFileKeySource(path, keyID string) (*FileKeySource, error) {
	if strings.TrimSpace(path) == "" {
		return nil, httpx.Errorf(httpx.CodeInvalidArgument, "snapshots: key file path is required")
	}
	if keyID == "" {
		keyID = "master"
	}
	if len(keyID) > keyIDMax {
		return nil, httpx.Errorf(httpx.CodeInvalidArgument, "snapshots: backup key id is too long")
	}
	return &FileKeySource{path: path, id: keyID}, nil
}

// NewVaultKeySource points at the vault master key inside dataDir, honouring SMUSH_MASTER_KEY_FILE
// exactly as internal/vault does so both packages derive from the same key.
func NewVaultKeySource(dataDir string) (*FileKeySource, error) {
	path := os.Getenv(masterKeyEn)
	if path == "" {
		path = filepath.Join(dataDir, "keys", "master.key")
	}
	return NewFileKeySource(path, "master")
}

// CurrentKey implements KeySource.
func (f *FileKeySource) CurrentKey(ctx context.Context) (string, []byte, error) {
	key, err := f.KeyByID(ctx, f.id)
	return f.id, key, err
}

// KeyByID implements KeySource. Files readable by group or other are refused, as in internal/vault.
func (f *FileKeySource) KeyByID(_ context.Context, id string) ([]byte, error) {
	if id != f.id {
		return nil, httpx.Errorf(httpx.CodeNotFound,
			"snapshots: this key source only holds key id %q, cannot open key id %q", f.id, redactID(id))
	}
	b, err := os.ReadFile(f.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, httpx.Errorf(httpx.CodeUnavailable,
				"snapshots: master key file %s is missing; restore it from the offline key backup", filepath.Base(f.path))
		}
		return nil, fmt.Errorf("snapshots: read master key: %w", err)
	}
	if fi, serr := os.Stat(f.path); serr == nil && fi.Mode().IsRegular() && fi.Mode().Perm()&0o077 != 0 {
		return nil, httpx.Errorf(httpx.CodeForbidden,
			"snapshots: master key file is readable by group or other; run: chmod 0600 %s", f.path)
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(b)))
	if err != nil {
		return nil, httpx.Errorf(httpx.CodeIncompatible, "snapshots: master key file is not valid base64")
	}
	if len(raw) != keySize {
		return nil, httpx.Errorf(httpx.CodeIncompatible,
			"snapshots: master key file must hold %d key bytes, got %d", keySize, len(raw))
	}
	return raw, nil
}

// StaticKeySource holds key material in memory; used by tests and by the CLI, which keeps the key
// only for the lifetime of one command.
type StaticKeySource struct {
	id  string
	key []byte
	old map[string][]byte
}

// NewStaticKeySource copies key, so the caller may zero its own buffer afterwards.
func NewStaticKeySource(id string, key []byte, old map[string][]byte) (*StaticKeySource, error) {
	if len(key) != keySize {
		return nil, httpx.Errorf(httpx.CodeInvalidArgument,
			"snapshots: backup master key must be %d bytes, got %d", keySize, len(key))
	}
	if id == "" || len(id) > keyIDMax {
		return nil, httpx.Errorf(httpx.CodeInvalidArgument, "snapshots: backup key id must be 1..%d characters", keyIDMax)
	}
	return &StaticKeySource{id: id, key: append([]byte(nil), key...), old: old}, nil
}

// CurrentKey implements KeySource.
func (s *StaticKeySource) CurrentKey(context.Context) (string, []byte, error) {
	return s.id, append([]byte(nil), s.key...), nil
}

// KeyByID implements KeySource.
func (s *StaticKeySource) KeyByID(_ context.Context, id string) ([]byte, error) {
	if id == s.id {
		return append([]byte(nil), s.key...), nil
	}
	if k, ok := s.old[id]; ok && len(k) == keySize {
		return append([]byte(nil), k...), nil
	}
	return nil, httpx.Errorf(httpx.CodeNotFound, "snapshots: unknown backup key id %q", redactID(id))
}

// deriveKey turns a master key plus the per-export salt into the 32-byte AEAD key.
func deriveKey(master, salt []byte) ([]byte, error) {
	if len(master) != keySize {
		return nil, httpx.Errorf(httpx.CodeInternal, "snapshots: backup master key must be %d bytes", keySize)
	}
	h := hkdf.New(sha256.New, master, salt, []byte(backupInfo))
	out := make([]byte, keySize)
	if _, err := io.ReadFull(h, out); err != nil {
		return nil, fmt.Errorf("snapshots: derive backup key: %w", err)
	}
	return out, nil
}

// seal encrypts plain and returns the self-describing envelope.
func seal(ctx context.Context, ks KeySource, plain []byte) ([]byte, error) {
	if ks == nil {
		return nil, httpx.Errorf(httpx.CodeInternal, "snapshots: no key source configured")
	}
	id, master, err := ks.CurrentKey(ctx)
	if err != nil {
		return nil, err
	}
	defer zero(master)
	if id == "" || len(id) > keyIDMax {
		return nil, httpx.Errorf(httpx.CodeInternal, "snapshots: key source returned an unusable key id")
	}
	salt := make([]byte, saltSize)
	if _, err := rand.Read(salt); err != nil {
		return nil, fmt.Errorf("snapshots: salt: %w", err)
	}
	key, err := deriveKey(master, salt)
	if err != nil {
		return nil, err
	}
	defer zero(key)
	aead, err := chacha20poly1305.NewX(key)
	if err != nil {
		return nil, fmt.Errorf("snapshots: aead: %w", err)
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, fmt.Errorf("snapshots: nonce: %w", err)
	}
	header := appendHeader(nil, id, salt, nonce, uint64(len(plain)))
	return append(header, aead.Seal(nil, nonce, plain, header)...), nil
}

// openEnvelope decrypts an export, returning the plaintext and the key id that protected it.
func openEnvelope(ctx context.Context, ks KeySource, env []byte, maxPlain int64) (plain []byte, keyID string, err error) {
	if ks == nil {
		return nil, "", httpx.Errorf(httpx.CodeInternal, "snapshots: no key source configured")
	}
	h, rest, err := parseHeader(env)
	if err != nil {
		return nil, "", err
	}
	master, err := ks.KeyByID(ctx, h.keyID)
	if err != nil {
		return nil, "", err
	}
	defer zero(master)
	if int64(h.plainSize) > maxPlain {
		return nil, "", httpx.Errorf(httpx.CodeQuota,
			"snapshots: backup payload is %d bytes, limit %d bytes", h.plainSize, maxPlain)
	}
	key, err := deriveKey(master, h.salt)
	if err != nil {
		return nil, "", err
	}
	defer zero(key)
	aead, err := chacha20poly1305.NewX(key)
	if err != nil {
		return nil, "", fmt.Errorf("snapshots: aead: %w", err)
	}
	if len(rest) < aead.Overhead() {
		return nil, "", tampered(h.keyID)
	}
	if plain, err = aead.Open(nil, h.nonce, rest, h.raw); err != nil {
		return nil, "", tampered(h.keyID)
	}
	if uint64(len(plain)) != h.plainSize {
		return nil, "", tampered(h.keyID)
	}
	return plain, h.keyID, nil
}

type envHeader struct {
	raw       []byte
	keyID     string
	salt      []byte
	nonce     []byte
	plainSize uint64
}

func appendHeader(dst []byte, keyID string, salt, nonce []byte, plainSize uint64) []byte {
	dst = append(dst, magic...)
	dst = append(dst, envVersion, envFlagEnc, byte(len(keyID)))
	dst = append(dst, keyID...)
	dst = append(dst, salt...)
	dst = append(dst, nonce...)
	var size [8]byte
	for i := 0; i < 8; i++ {
		size[i] = byte(plainSize >> (8 * uint(7-i)))
	}
	return append(dst, size[:]...)
}

func parseHeader(env []byte) (envHeader, []byte, error) {
	bad := func(why string) (envHeader, []byte, error) {
		return envHeader{}, nil, httpx.Errorf(httpx.CodeIncompatible, "snapshots: %s", why)
	}
	min := len(magic) + 4 + saltSize + nonceSize + 8
	if len(env) < min {
		return bad("backup export is truncated")
	}
	if string(env[:len(magic)]) != magic {
		return bad("backup export is not a Smush encrypted export")
	}
	i := len(magic)
	if env[i] != envVersion {
		return bad(fmt.Sprintf("unsupported backup export version %d", env[i]))
	}
	i++
	if env[i] != envFlagEnc {
		return bad(fmt.Sprintf("unsupported backup export transform %d", env[i]))
	}
	i++
	idLen := int(env[i])
	i++
	if idLen < 1 || idLen > keyIDMax || len(env) < i+idLen+saltSize+nonceSize+8 {
		return bad("backup export header is malformed")
	}
	h := envHeader{
		keyID: string(env[i : i+idLen]),
		salt:  env[i+idLen : i+idLen+saltSize],
		nonce: env[i+idLen+saltSize : i+idLen+saltSize+nonceSize],
	}
	sizeBytes := env[i+idLen+saltSize+nonceSize : i+idLen+saltSize+nonceSize+8]
	h.raw = env[:i+idLen+saltSize+nonceSize+8]
	for _, c := range sizeBytes {
		h.plainSize = h.plainSize<<8 | uint64(c)
	}
	return h, env[len(h.raw):], nil
}

func tampered(keyID string) error {
	return httpx.Errorf(httpx.CodeIncompatible,
		"snapshots: backup export failed authentication (tampered content or wrong master key, key id %q)", redactID(keyID))
}

func zero(b []byte) {
	for i := range b {
		b[i] = 0
	}
}

// redactID bounds and flattens a key id echoed in an error message.
func redactID(s string) string {
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	if len(s) > 64 {
		return s[:61] + "..."
	}
	return s
}
