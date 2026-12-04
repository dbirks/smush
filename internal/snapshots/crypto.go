package snapshots

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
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
	envVersion  = byte(2) // v1 (no source identity) is rejected, see parseHeader
	envFlagEnc  = byte(1) // the only transform today: XChaCha20-Poly1305
	saltSize    = 16
	nonceSize   = 24
	keyIDMax    = 64
	keySize     = 32
	masterKeyEn = "SMUSH_MASTER_KEY_FILE"
)

// identityVersion is the manifest format recorded in envIdentity.V.
const identityVersion = 1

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

// NewVaultKeySource moved to vaultkeys.go: the version-aware key source wired to the vault
// keyring (M4-007).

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

// envIdentity is the versioned manifest bound into the envelope's AEAD associated data (M4-002):
// server id, app id, backup id and format. It is generated by the sealing server, authenticated
// with the ciphertext, and verified against the snapshot row and this server before a restore is
// planned or applied, so a backup copied from another server or mis-associated with another app's
// row is rejected instead of restored. Fields are serialised in fixed order; on open the version
// and the binding fields are checked after decryption authenticates the bytes.
type envIdentity struct {
	V        int    `json:"v"`
	ServerID string `json:"serverId"`
	AppID    string `json:"appId"`
	BackupID string `json:"backupId"`
	Kind     string `json:"kind"`
	Format   string `json:"format"`
}

// identityJSON is the canonical bytes of ident as stored in the envelope and fed to the AEAD.
func (id envIdentity) identityJSON() ([]byte, error) {
	b, err := json.Marshal(id)
	if err != nil {
		return nil, fmt.Errorf("snapshots: backup identity is not serialisable: %w", err)
	}
	return b, nil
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

// seal encrypts plain under the current key and binds ident to the result via AEAD associated
// data: the envelope only authenticates as (header || manifest) with the right key.
func seal(ctx context.Context, ks KeySource, plain []byte, ident envIdentity) ([]byte, error) {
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
	if ident.V != identityVersion || ident.ServerID == "" || ident.AppID == "" || ident.BackupID == "" ||
		ident.Kind == "" || ident.Format == "" {
		return nil, httpx.Errorf(httpx.CodeInternal, "snapshots: backup identity is incomplete")
	}
	manifest, err := ident.identityJSON()
	if err != nil {
		return nil, err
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
	header := appendHeader(nil, id, salt, nonce, uint64(len(plain)), manifest)
	return append(header, aead.Seal(nil, nonce, plain, header)...), nil
}

// openEnvelope decrypts an export, returning the plaintext, the key id that protected it and the
// source identity bound into the envelope.
func openEnvelope(ctx context.Context, ks KeySource, env []byte, maxPlain int64) (plain []byte, keyID string, ident envIdentity, err error) {
	if ks == nil {
		return nil, "", envIdentity{}, httpx.Errorf(httpx.CodeInternal, "snapshots: no key source configured")
	}
	h, rest, err := parseHeader(env)
	if err != nil {
		return nil, "", envIdentity{}, err
	}
	master, err := ks.KeyByID(ctx, h.keyID)
	if err != nil {
		return nil, "", envIdentity{}, err
	}
	defer zero(master)
	if int64(h.plainSize) > maxPlain {
		return nil, "", envIdentity{}, httpx.Errorf(httpx.CodeQuota,
			"snapshots: backup payload is %d bytes, limit %d bytes", h.plainSize, maxPlain)
	}
	key, err := deriveKey(master, h.salt)
	if err != nil {
		return nil, "", envIdentity{}, err
	}
	defer zero(key)
	aead, err := chacha20poly1305.NewX(key)
	if err != nil {
		return nil, "", envIdentity{}, fmt.Errorf("snapshots: aead: %w", err)
	}
	if len(rest) < aead.Overhead() {
		return nil, "", envIdentity{}, tampered(h.keyID)
	}
	if plain, err = aead.Open(nil, h.nonce, rest, h.raw); err != nil {
		return nil, "", envIdentity{}, tampered(h.keyID)
	}
	if uint64(len(plain)) != h.plainSize {
		return nil, "", envIdentity{}, tampered(h.keyID)
	}
	return plain, h.keyID, h.ident, nil
}

type envHeader struct {
	raw       []byte
	keyID     string
	salt      []byte
	nonce     []byte
	plainSize uint64
	ident     envIdentity
}

func appendHeader(dst []byte, keyID string, salt, nonce []byte, plainSize uint64, manifest []byte) []byte {
	dst = append(dst, magic...)
	dst = append(dst, envVersion, envFlagEnc, byte(len(keyID)))
	dst = append(dst, keyID...)
	dst = append(dst, salt...)
	dst = append(dst, nonce...)
	var size [12]byte
	for i := 0; i < 8; i++ {
		size[i] = byte(plainSize >> (8 * uint(7-i)))
	}
	for i := 0; i < 4; i++ {
		size[8+i] = byte(len(manifest) >> (8 * uint(3-i)))
	}
	dst = append(dst, size[:]...)
	return append(dst, manifest...)
}

func parseHeader(env []byte) (envHeader, []byte, error) {
	bad := func(why string) (envHeader, []byte, error) {
		return envHeader{}, nil, httpx.Errorf(httpx.CodeIncompatible, "snapshots: %s", why)
	}
	min := len(magic) + 4 + saltSize + nonceSize + 12
	if len(env) < min {
		return bad("backup export is truncated")
	}
	if string(env[:len(magic)]) != magic {
		return bad("backup export is not a Smush encrypted export")
	}
	i := len(magic)
	if env[i] == 1 {
		return bad("unsupported backup export version 1: v1 exports carry no source identity and are no longer accepted, re-create the backup")
	}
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
	if idLen < 1 || idLen > keyIDMax || len(env) < i+idLen+saltSize+nonceSize+12 {
		return bad("backup export header is malformed")
	}
	h := envHeader{
		keyID: string(env[i : i+idLen]),
		salt:  env[i+idLen : i+idLen+saltSize],
		nonce: env[i+idLen+saltSize : i+idLen+saltSize+nonceSize],
	}
	sizeBytes := env[i+idLen+saltSize+nonceSize : i+idLen+saltSize+nonceSize+12]
	for _, c := range sizeBytes[:8] {
		h.plainSize = h.plainSize<<8 | uint64(c)
	}
	manifestLen := int(sizeBytes[8])<<24 | int(sizeBytes[9])<<16 | int(sizeBytes[10])<<8 | int(sizeBytes[11])
	h.raw = env[:i+idLen+saltSize+nonceSize+12+manifestLen]
	if len(env) < len(h.raw) {
		return bad("backup export manifest is truncated")
	}
	if err := json.Unmarshal(h.raw[len(h.raw)-manifestLen:], &h.ident); err != nil {
		return bad("backup export manifest is not valid JSON")
	}
	if h.ident.V != identityVersion {
		return bad(fmt.Sprintf("unsupported backup identity version %d", h.ident.V))
	}
	if h.ident.ServerID == "" || h.ident.AppID == "" || h.ident.BackupID == "" || h.ident.Kind == "" || h.ident.Format == "" {
		return bad("backup export identity is incomplete")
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
