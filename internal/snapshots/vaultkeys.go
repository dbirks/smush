package snapshots

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/dbirks/smush/internal/httpx"
)

// VaultKeySource is the version-aware KeySource wired to the vault keyring (M4-007). It reads the
// same files internal/vault manages — <dataDir>/keys/VERSION plus master.key (version 1) and
// master.v<N>.key (later versions) — so backups created after a rotation are sealed under the new
// key version, the envelope records that version in its key id, and older backups still decrypt
// with the key version they recorded: rotation keeps the old key files, and this source can read
// any of them by the id stored in the envelope.
//
// After a rotation, Service.RekeyBackups re-wraps older backups under the active key version and
// Service.CheckKeyRetirement verifies no stored backup still references a historical key id before
// its key file is removed.
//
// The keyring is re-read on every call, so a rotation takes effect without a restart and a
// restarted server finds both the active and the retained historical keys. SMUSH_MASTER_KEY_FILE
// pins the source to version 1 of the named file, exactly as internal/vault does.
type VaultKeySource struct {
	dataDir string
}

// NewVaultKeySource returns a KeySource over the vault keyring under dataDir (or the key file
// named by SMUSH_MASTER_KEY_FILE when set).
func NewVaultKeySource(dataDir string) (*VaultKeySource, error) {
	if strings.TrimSpace(dataDir) == "" {
		return nil, httpx.Errorf(httpx.CodeInvalidArgument, "snapshots: key data dir is required")
	}
	return &VaultKeySource{dataDir: dataDir}, nil
}

// KeyIDForVersion maps a vault key version (>= 1) to its backup envelope key id.
// Version 1 is "master" (the pre-rotation layout); later versions are "master.v<N>".
func KeyIDForVersion(n int) (string, error) {
	if n < 1 || n > 1_000_000 {
		return "", httpx.Errorf(httpx.CodeInvalidArgument, "snapshots: invalid vault key version %d", n)
	}
	return keyIDForVersion(n), nil
}

// keyIDForVersion maps a vault key version to the key id recorded in backup envelopes: version 1
// is "master" (the pre-rotation layout), later versions "master.v<N>".
func keyIDForVersion(n int) string {
	if n <= 1 {
		return "master"
	}
	return fmt.Sprintf("master.v%d", n)
}

// versionForKeyID inverts keyIDForVersion; ids that name no key version are not found.
func versionForKeyID(id string) (int, error) {
	switch {
	case id == "master":
		return 1, nil
	case strings.HasPrefix(id, "master.v"):
		n, err := strconv.Atoi(strings.TrimPrefix(id, "master.v"))
		if err != nil || n < 2 || n > 1_000_000 {
			return 0, httpx.Errorf(httpx.CodeNotFound, "snapshots: unknown backup key id %q", redactID(id))
		}
		return n, nil
	default:
		return 0, httpx.Errorf(httpx.CodeNotFound, "snapshots: unknown backup key id %q", redactID(id))
	}
}

func (v *VaultKeySource) keyPath(n int) string {
	if n <= 1 {
		return filepath.Join(v.dataDir, "keys", "master.key")
	}
	return filepath.Join(v.dataDir, "keys", fmt.Sprintf("master.v%d.key", n))
}

// fileSource adapts one key file, inheriting FileKeySource's 0600 permission check, base64 decode
// and 32-byte length check.
func (v *VaultKeySource) fileSource(n int) (*FileKeySource, error) {
	return NewFileKeySource(v.keyPath(n), keyIDForVersion(n))
}

// activeVersion is the keyring's active version: 1 for the env source, otherwise the number in
// <dataDir>/keys/VERSION, read fresh on every call. An absent keyring means the vault has not
// bootstrapped yet; version 1 keeps first-run backup creation and bootstrapping interleavable.
func (v *VaultKeySource) activeVersion() (int, error) {
	if os.Getenv(masterKeyEn) != "" {
		return 1, nil
	}
	b, err := os.ReadFile(filepath.Join(v.dataDir, "keys", "VERSION"))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 1, nil
		}
		return 0, fmt.Errorf("snapshots: read key version: %w", err)
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || n < 1 {
		return 0, httpx.Errorf(httpx.CodeInternal, "snapshots: invalid key version file content %q", redactID(string(b)))
	}
	return n, nil
}

// CurrentKey implements KeySource: the active vault key version.
func (v *VaultKeySource) CurrentKey(ctx context.Context) (string, []byte, error) {
	if env := os.Getenv(masterKeyEn); env != "" {
		fs, err := NewFileKeySource(env, "master")
		if err != nil {
			return "", nil, err
		}
		return fs.CurrentKey(ctx)
	}
	n, err := v.activeVersion()
	if err != nil {
		return "", nil, err
	}
	fs, err := v.fileSource(n)
	if err != nil {
		return "", nil, err
	}
	return fs.CurrentKey(ctx)
}

// KeyByID implements KeySource: any version the keyring still holds, so backups from before a
// rotation keep decrypting after it.
func (v *VaultKeySource) KeyByID(ctx context.Context, id string) ([]byte, error) {
	if env := os.Getenv(masterKeyEn); env != "" {
		fs, err := NewFileKeySource(env, "master")
		if err != nil {
			return nil, err
		}
		return fs.KeyByID(ctx, id)
	}
	n, err := versionForKeyID(id)
	if err != nil {
		return nil, err
	}
	fs, err := v.fileSource(n)
	if err != nil {
		return nil, err
	}
	return fs.KeyByID(ctx, keyIDForVersion(n))
}
