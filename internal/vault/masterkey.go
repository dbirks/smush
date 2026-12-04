package vault

import (
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"

	"github.com/dbirks/smush/internal/httpx"

	"golang.org/x/crypto/chacha20poly1305"
)

// keyLen is the XChaCha20-Poly1305 key size in bytes.
const keyLen = chacha20poly1305.KeySize

// keyRing holds the master keys of this instance, indexed by key version. The active version is the
// highest one; Rotate adds a new version and re-encrypts all secrets with it.
//
// Key sources (SEC-01), in order:
//  1. SMUSH_MASTER_KEY_FILE — path to a base64-encoded 32-byte key file (container bootstrap). The
//     env source is pinned to version 1 and cannot be rotated in place.
//  2. <dataDir>/keys/master.key — created 0600 on first run; rotated versions live in master.v<N>.key
//     with the active version recorded in <dataDir>/keys/VERSION.
//
// Files readable by group or other are refused on unix; the remedy is spelled out in the error.
type keyRing struct {
	mu         sync.RWMutex
	dir        string // keys directory ("" when the env source is used)
	envPath    string // SMUSH_MASTER_KEY_FILE path ("" when unset)
	active     int
	envVersion *keyVersion
	files      map[int]*keyVersion
}

// ErrKeyMissing identifies a master key that must be restored from backup.
//
// The Error text is client-safe: it names the version only, never the key file path, because this
// error is returned verbatim from secret resolution (internal/vault/vault.go decryptLocked) and so
// can reach an API response. Path is kept on the type for log lines and CLI output only.
type ErrKeyMissing struct {
	Version int
	Path    string
}

func (e *ErrKeyMissing) Error() string {
	return fmt.Sprintf("restore master key version %d from backup", e.Version)
}

// Detail returns the operator-facing message with the key file path. Log and CLI only: never put
// this on an error the API can see.
func (e *ErrKeyMissing) Detail() string {
	return fmt.Sprintf("restore master key version %d from backup into %s", e.Version, e.Path)
}

// Unwrap exposes a Problem so httpx.WriteError renders a fixed code and the path-free message
// instead of treating the error as an unknown internal failure.
//
// The code must be one httpx.Status maps. It used to be "FAILED_PRECONDITION", which is outside the
// code vocabulary ARCHITECTURE.md §3 allows and therefore fell through Status's default to a 500:
// a caller resolving a secret whose master-key version is gone got an "internal error"-shaped
// failure that looks like a server bug and invites retries, when the real situation is that this
// instance's keyring can no longer process that record. Report INCOMPATIBLE (422) instead, not
// retryable, the same code internal/snapshots uses for master-key failures; the message stays
// path-free and names the version the operator must restore.
func (e *ErrKeyMissing) Unwrap() error {
	return httpx.Errorf(httpx.CodeIncompatible, "%s", e.Error())
}

type keyVersion struct {
	num  int
	path string
	aead cipher.AEAD
}

// newKeyRing loads (or bootstraps) the master key set.
func newKeyRing(dataDir string) (*keyRing, error) {
	k := &keyRing{dir: filepath.Join(dataDir, "keys"), files: map[int]*keyVersion{}}
	if envPath := os.Getenv("SMUSH_MASTER_KEY_FILE"); envPath != "" {
		k.envPath = envPath
	}
	if k.envPath != "" {
		cv, err := k.loadFile(k.envPath, 1)
		if err != nil {
			return nil, err
		}
		k.envVersion, k.active = cv, 1
		return k, nil
	}
	if err := os.MkdirAll(k.dir, 0o700); err != nil {
		return nil, fmt.Errorf("create keys directory %s: %w", k.dir, err)
	}
	if err := os.Chmod(k.dir, 0o700); err != nil {
		return nil, fmt.Errorf("secure keys directory %s: %w", k.dir, err)
	}
	if _, err := os.Stat(k.versionPath()); errors.Is(err, fs.ErrNotExist) {
		entries, err := os.ReadDir(k.dir)
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), ".master-key-") {
				if err := os.Remove(filepath.Join(k.dir, entry.Name())); err != nil {
					return nil, err
				}
			}
		}
		entries, err = os.ReadDir(k.dir)
		if err != nil {
			return nil, err
		}
		if len(entries) != 0 {
			if _, err := k.loadFile(k.pathFor(1), 1); err != nil {
				return nil, fmt.Errorf("keyring has files but no VERSION: %w", err)
			}
			if err := k.writeVersion(1); err != nil {
				return nil, err
			}
		} else {
			if _, err := k.createKeyFile(k.pathFor(1)); err != nil {
				return nil, err
			}
			if err := k.writeVersion(1); err != nil {
				return nil, err
			}
		}
	}
	active, err := k.readVersion()
	if err != nil {
		return nil, err
	}
	if _, err := k.loadFile(k.pathFor(active), active); err != nil {
		return nil, err
	}
	k.active = active
	return k, nil
}

func (k *keyRing) versionPath() string { return filepath.Join(k.dir, "VERSION") }

// pathFor maps a key version to its file name: version 1 is master.key, later ones master.v<N>.key.
func (k *keyRing) pathFor(version int) string {
	if version <= 1 {
		return filepath.Join(k.dir, "master.key")
	}
	return filepath.Join(k.dir, fmt.Sprintf("master.v%d.key", version))
}

func (k *keyRing) readVersion() (int, error) {
	b, err := k.readGuarded(k.versionPath())
	if err != nil {
		return 0, fmt.Errorf("read key version file: %w", err)
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || n < 1 {
		return 0, fmt.Errorf("invalid key version file %s", k.versionPath())
	}
	return n, nil
}

func (k *keyRing) writeVersion(n int) error {
	return k.writeFileAtomic(k.versionPath(), []byte(strconv.Itoa(n)+"\n"))
}

// loadFile reads, decodes and caches an existing key file. Caller holds the lock when shared.
func (k *keyRing) loadFile(path string, version int) (*keyVersion, error) {
	if cv, ok := k.files[version]; ok && cv.path == path {
		return cv, nil
	}
	b, err := k.readGuarded(path)
	if errors.Is(err, fs.ErrNotExist) {
		// The path goes to the log line only; the error itself stays client-safe.
		slog.Warn("vault: master key file missing", "version", version, "path", path)
		return nil, &ErrKeyMissing{Version: version, Path: path}
	}
	if err != nil {
		return nil, err
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(b)))
	if err != nil {
		return nil, fmt.Errorf("master key file %s is not valid base64: regenerate or restore it from backup", path)
	}
	if len(raw) != keyLen {
		return nil, fmt.Errorf("master key file %s must contain %d key bytes, got %d", path, keyLen, len(raw))
	}
	aead, err := chacha20poly1305.NewX(raw)
	zero(raw)
	if err != nil {
		return nil, fmt.Errorf("master key %s: %w", path, err)
	}
	cv := &keyVersion{num: version, path: path, aead: aead}
	k.files[version] = cv
	return cv, nil
}

// createKeyFile writes a fresh random key with an exclusive create and 0600 mode.
func (k *keyRing) createKeyFile(path string) ([]byte, error) {
	raw := make([]byte, keyLen)
	if _, err := rand.Read(raw); err != nil {
		return nil, fmt.Errorf("generate master key: %w", err)
	}
	enc := append([]byte(base64.StdEncoding.EncodeToString(raw)), '\n')
	zero(raw)
	if _, err := os.Stat(path); err == nil {
		return nil, fs.ErrExist
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	f, err := os.CreateTemp(k.dir, ".master-key-*")
	if err != nil {
		return nil, fmt.Errorf("create master key file %s: %w", path, err)
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if _, err := f.Write(enc); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return nil, fmt.Errorf("write master key file %s: %w", path, err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return nil, err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return nil, fmt.Errorf("write master key file %s: %w", path, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return nil, err
	}
	if err := syncDir(k.dir); err != nil {
		return nil, err
	}
	return enc, nil
}

// readGuarded reads a key file, refusing group/other access on platforms with Unix permissions.
func (k *keyRing) readGuarded(path string) ([]byte, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if permTooOpen(fi.Mode()) {
		return nil, fmt.Errorf("master key file %s is accessible to group or other; run: chmod 0600 %s", path, path)
	}
	return os.ReadFile(path)
}

// writeFileAtomic writes tmp then renames over path, with 0600 enforced after create.
func (k *keyRing) writeFileAtomic(path string, data []byte) error {
	tmp := path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return fmt.Errorf("secure %s: %w", path, err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("replace %s: %w", path, err)
	}
	return syncDir(k.dir)
}

func syncDir(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

// rotate creates key version active+1 and returns it. Not supported for the env key source.
func (k *keyRing) rotate() (*keyVersion, error) {
	if k.envPath != "" {
		return nil, fmt.Errorf("key rotation is not supported with SMUSH_MASTER_KEY_FILE; replace the mounted key and re-encrypt via an offline tool")
	}
	next := k.active + 1
	if _, err := os.Stat(k.pathFor(next)); errors.Is(err, fs.ErrNotExist) {
		if _, err := k.createKeyFile(k.pathFor(next)); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	cv, err := k.loadFile(k.pathFor(next), next)
	if err != nil {
		return nil, err
	}
	return cv, nil
}

// get returns the AEAD for a key version, loading it on demand (old versions stay readable so
// ciphertext produced before a crash can still be recovered until Rotate completes).
func (k *keyRing) get(version int) (*keyVersion, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.getLocked(version)
}

func (k *keyRing) getLocked(version int) (*keyVersion, error) {
	if k.envVersion != nil && version == k.envVersion.num {
		return k.envVersion, nil
	}
	if cv, ok := k.files[version]; ok {
		return cv, nil
	}
	if k.envPath != "" {
		return nil, fmt.Errorf("unknown master key version %d (env key source only has version 1)", version)
	}
	return k.loadFile(k.pathFor(version), version)
}

func (k *keyRing) current() *keyVersion {
	if k.envVersion != nil {
		return k.envVersion
	}
	return k.files[k.active]
}

func zero(b []byte) {
	for i := range b {
		b[i] = 0
	}
}

// permTooOpen reports whether the Unix permission bits grant group or other any access. Windows and
// other platforms without a Unix mode carry no such bits (Stat reports 0444/0666), so the check is
// skipped there; the task scope is "refuse on unix".
func permTooOpen(mode fs.FileMode) bool {
	if runtime.GOOS == "windows" || runtime.GOOS == "js" || runtime.GOOS == "plan9" {
		return false
	}
	return mode.IsRegular() && mode.Perm()&0o077 != 0
}
