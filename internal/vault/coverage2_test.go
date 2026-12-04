package vault

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/dbirks/smush/internal/testutil"
)

// cov2KeyFile returns an obviously fake base64 master key of n raw bytes.
func cov2KeyFile(t *testing.T, seed byte, n int) []byte {
	t.Helper()
	raw := make([]byte, n)
	for i := range raw {
		raw[i] = seed + byte(i)
	}
	return append([]byte(base64.StdEncoding.EncodeToString(raw)), '\n')
}

// cov2Write writes data to path and forces mode (os.WriteFile keeps the mode of an existing file).
func cov2Write(t *testing.T, path string, mode os.FileMode, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, mode); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatalf("chmod %s: %v", path, err)
	}
}

// cov2RequireUnixMode skips platforms where the unix permission guard does not apply.
func cov2RequireUnixMode(t *testing.T) {
	t.Helper()
	switch runtime.GOOS {
	case "windows", "js", "plan9":
		t.Skip("unix permission bits are not modelled on " + runtime.GOOS)
	}
}

func TestOpenEnvKeyMissingFile(t *testing.T) {
	dataDir := t.TempDir()
	keyPath := filepath.Join(t.TempDir(), "boot.key")
	t.Setenv("SMUSH_MASTER_KEY_FILE", keyPath)

	_, err := Open(testutil.DB(t), dataDir, testutil.NewClock().Now)
	assertMissingKey(t, err, 1, keyPath)
	if _, statErr := os.Stat(filepath.Join(dataDir, "keys")); !errors.Is(statErr, fs.ErrNotExist) {
		t.Fatalf("env key source created a file-backed keys directory: %v", statErr)
	}
}

func TestOpenEnvKeyMalformed(t *testing.T) {
	for _, tc := range []struct {
		name string
		data []byte
		want string
	}{
		{"not-base64", []byte("this-is-not-base64!\n"), "not valid base64"},
		{"empty-file", []byte("\n"), "must contain 32 key bytes, got 0"},
		{"short-key", cov2KeyFile(t, 3, 16), "must contain 32 key bytes, got 16"},
		{"long-key", cov2KeyFile(t, 5, 48), "must contain 32 key bytes, got 48"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dataDir := t.TempDir()
			keyPath := filepath.Join(t.TempDir(), "boot.key")
			cov2Write(t, keyPath, 0o600, tc.data)
			t.Setenv("SMUSH_MASTER_KEY_FILE", keyPath)

			_, err := Open(testutil.DB(t), dataDir, testutil.NewClock().Now)
			if err == nil {
				t.Fatalf("Open accepted a malformed env master key (%s)", tc.name)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want it to mention %q", err, tc.want)
			}
			var missing *ErrKeyMissing
			if errors.As(err, &missing) {
				t.Fatalf("malformed key reported as a restorable-backup error: %v", err)
			}
			if _, statErr := os.Stat(filepath.Join(dataDir, "keys")); !errors.Is(statErr, fs.ErrNotExist) {
				t.Fatalf("failed env bootstrap created a keys directory: %v", statErr)
			}
		})
	}
}

func TestOpenEnvKeyDirectoryIsNotAMissingKey(t *testing.T) {
	cov2RequireUnixMode(t)
	keyPath := filepath.Join(t.TempDir(), "boot.key")
	if err := os.Mkdir(keyPath, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SMUSH_MASTER_KEY_FILE", keyPath)

	_, err := Open(testutil.DB(t), t.TempDir(), testutil.NewClock().Now)
	if err == nil {
		t.Fatal("Open accepted a directory as the env master key")
	}
	var missing *ErrKeyMissing
	if errors.As(err, &missing) {
		t.Fatalf("unreadable key reported as missing (invites the operator to generate one): %v", err)
	}
}

func TestOpenRefusesKeysPathOccupiedByFile(t *testing.T) {
	dataDir := t.TempDir()
	blocker := filepath.Join(dataDir, "keys")
	cov2Write(t, blocker, 0o600, []byte("not a directory\n"))

	_, err := Open(testutil.DB(t), dataDir, testutil.NewClock().Now)
	if err == nil {
		t.Fatal("Open succeeded with <dataDir>/keys occupied by a regular file")
	}
	if !strings.Contains(err.Error(), "create keys directory") {
		t.Fatalf("error = %v, want it to name the keys directory it could not create", err)
	}
}

func TestBootstrapClearsStaleKeyTempFiles(t *testing.T) {
	dir := t.TempDir()
	keys := filepath.Join(dir, "keys")
	if err := os.Mkdir(keys, 0o700); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(keys, ".master-key-1234")
	cov2Write(t, stale, 0o600, []byte("leftover from a killed process\n"))

	v, err := Open(testutil.DB(t), dir, testutil.NewClock().Now)
	if err != nil {
		t.Fatalf("Open with a stale key temp file: %v", err)
	}
	if _, statErr := os.Stat(stale); !errors.Is(statErr, fs.ErrNotExist) {
		t.Fatalf("stale temp file survived bootstrap: %v", statErr)
	}
	assertNoTempFiles(t, keys)
	fi, err := os.Stat(filepath.Join(keys, "master.key"))
	if err != nil {
		t.Fatalf("bootstrap created no master.key: %v", err)
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		t.Fatalf("bootstrap master.key mode = %o, want 0600", perm)
	}
	if kfi, err := os.Stat(keys); err != nil || kfi.Mode().Perm() != 0o700 {
		t.Fatalf("keys dir mode = %v err=%v, want 0700", kfi.Mode().Perm(), err)
	}
	if b, err := os.ReadFile(filepath.Join(keys, "VERSION")); err != nil || string(b) != "1\n" {
		t.Fatalf("VERSION = %q err=%v, want \"1\\n\"", b, err)
	}
	// The freshly bootstrapped ring is usable and stamps version 1 on new rows.
	if _, err := v.Set(context.Background(), "boot.check", []byte("fake-boot-value")); err != nil {
		t.Fatal(err)
	}
	if vers := cov2KeyVersions(t, v); len(vers) != 1 || vers[0] != 1 {
		t.Fatalf("key_version = %v, want [1]", vers)
	}
}

func TestBootstrapRestoresKeyWithoutVersionMarker(t *testing.T) {
	src, dir := openTestVault(t)
	if _, err := src.Set(context.Background(), "restore.me", []byte("fake-restored-value")); err != nil {
		t.Fatal(err)
	}
	srcKey, err := os.ReadFile(filepath.Join(dir, "keys", "master.key"))
	if err != nil {
		t.Fatal(err)
	}

	// A restored backup: the key file only, in a brand-new data dir, no VERSION marker.
	newDir := t.TempDir()
	newKeys := filepath.Join(newDir, "keys")
	if err := os.Mkdir(newKeys, 0o700); err != nil {
		t.Fatal(err)
	}
	restored := filepath.Join(newKeys, "master.key")
	cov2Write(t, restored, 0o600, srcKey)

	reopened, err := Open(src.db, newDir, testutil.NewClock().Now)
	if err != nil {
		t.Fatalf("Open from a restored key file: %v", err)
	}
	if got := string(mustResolve(t, reopened, "restore.me")); got != "fake-restored-value" {
		t.Fatalf("Resolve = %q, want the pre-restore value", got)
	}
	if b, err := os.ReadFile(filepath.Join(newKeys, "VERSION")); err != nil || string(b) != "1\n" {
		t.Fatalf("VERSION after restore = %q err=%v, want \"1\\n\"", b, err)
	}
	if fi, err := os.Stat(restored); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("restored key mode = %v err=%v, want 0600", fi.Mode().Perm(), err)
	}
}

func TestBootstrapRefusesKeyringWithoutVersionMarker(t *testing.T) {
	dir := t.TempDir()
	keys := filepath.Join(dir, "keys")
	if err := os.Mkdir(keys, 0o700); err != nil {
		t.Fatal(err)
	}
	// Files present but no master.key: generating a fresh key would silently lose every secret.
	cov2Write(t, filepath.Join(keys, "master.v2.key"), 0o600, fakeKeyFile(t, 8))

	_, err := Open(testutil.DB(t), dir, testutil.NewClock().Now)
	if err == nil {
		t.Fatal("Open bootstrapped a new key over an inconsistent keyring")
	}
	if !strings.Contains(err.Error(), "keyring has files but no VERSION") {
		t.Fatalf("error = %v, want the inconsistent-keyring diagnosis", err)
	}
	assertMissingKey(t, err, 1, filepath.Join(keys, "master.key"))
	if _, statErr := os.Stat(filepath.Join(keys, "master.key")); !errors.Is(statErr, fs.ErrNotExist) {
		t.Fatalf("Open created master.key anyway: %v", statErr)
	}
	if _, statErr := os.Stat(filepath.Join(keys, "VERSION")); !errors.Is(statErr, fs.ErrNotExist) {
		t.Fatalf("Open wrote a VERSION marker over an inconsistent keyring: %v", statErr)
	}
}

func TestReadVersionRejectsGarbage(t *testing.T) {
	for _, tc := range []struct{ name, content string }{
		{"empty", ""},
		{"newline", "\n"},
		{"zero", "0"},
		{"negative", "-1"},
		{"letters", "abc"},
		{"float", "1.5"},
		{"spaces", "  "},
		{"overflow", "99999999999999999999"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, dir := openTestVault(t)
			versionPath := filepath.Join(dir, "keys", "VERSION")
			content := tc.content
			cov2Write(t, versionPath, 0o600, []byte(content))

			_, err := Open(testutil.DB(t), dir, testutil.NewClock().Now)
			if err == nil {
				t.Fatalf("Open accepted VERSION=%q", content)
			}
			if !strings.Contains(err.Error(), "invalid key version file") {
				t.Fatalf("error = %v, want the invalid-version-file diagnosis", err)
			}
			if !strings.Contains(err.Error(), versionPath) {
				t.Fatalf("error = %v, want it to name %s", err, versionPath)
			}
		})
	}
}

func TestReadVersionRefusesGroupReadableMarker(t *testing.T) {
	cov2RequireUnixMode(t)
	_, dir := openTestVault(t)
	versionPath := filepath.Join(dir, "keys", "VERSION")
	if err := os.Chmod(versionPath, 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := Open(testutil.DB(t), dir, testutil.NewClock().Now)
	if err == nil {
		t.Fatal("Open accepted a group-readable VERSION marker")
	}
	if !strings.Contains(err.Error(), "read key version file") || !strings.Contains(err.Error(), "chmod 0600") {
		t.Fatalf("error = %v, want the guarded-read diagnosis with a remedy", err)
	}
	if err := os.Chmod(versionPath, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(testutil.DB(t), dir, testutil.NewClock().Now); err != nil {
		t.Fatalf("Open after tightening the marker: %v", err)
	}
}

func TestLoadFileRejectsMalformedKeyFiles(t *testing.T) {
	for _, tc := range []struct {
		name string
		data []byte
		want string
	}{
		{"not-base64", []byte("%%%%not-base64%%%%\n"), "not valid base64"},
		{"wrong-length", cov2KeyFile(t, 11, 31), "must contain 32 key bytes, got 31"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			k := newAtomicRing(t)
			path := k.pathFor(4)
			cov2Write(t, path, 0o600, tc.data)

			if _, err := k.loadFile(path, 4); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("loadFile = %v, want it to mention %q", err, tc.want)
			}
			// A broken key must not be cached: restoring the same version has to re-read the file.
			if len(k.files) != 0 {
				t.Fatalf("malformed key cached: %v", k.files)
			}
			cov2Write(t, path, 0o600, fakeKeyFile(t, 12))
			cv, err := k.loadFile(path, 4)
			if err != nil {
				t.Fatalf("loadFile after restoring a valid key: %v", err)
			}
			if cv.num != 4 || cv.aead == nil {
				t.Fatalf("loaded key = %+v", cv)
			}
		})
	}
}

func TestLoadFileCachesByKeyVersion(t *testing.T) {
	k := newAtomicRing(t)
	path := k.pathFor(2)
	cov2Write(t, path, 0o600, fakeKeyFile(t, 4))

	first, err := k.loadFile(path, 2)
	if err != nil {
		t.Fatal(err)
	}
	second, err := k.loadFile(path, 2)
	if err != nil {
		t.Fatal(err)
	}
	if first != second {
		t.Fatal("loadFile rebuilt the AEAD instead of using the cache")
	}
	// The same version under a different path is a different key and must be re-read.
	other := filepath.Join(k.dir, "restored.key")
	cov2Write(t, other, 0o600, fakeKeyFile(t, 5))
	third, err := k.loadFile(other, 2)
	if err != nil {
		t.Fatalf("loadFile of the same version at another path: %v", err)
	}
	if third == first || bytes.Equal(cov2Seal(t, first), cov2Seal(t, third)) {
		t.Fatal("loadFile returned the cached key for a different key file")
	}
}

// cov2Seal seals a fixed probe under cv with a fixed nonce, so two keys give comparable output.
func cov2Seal(t *testing.T, cv *keyVersion) []byte {
	t.Helper()
	nonce := make([]byte, cv.aead.NonceSize())
	return cv.aead.Seal(nil, nonce, []byte("fake-probe"), nonce)
}

func TestCreateKeyFileRefusesExistingPath(t *testing.T) {
	k := newAtomicRing(t)
	path := k.pathFor(1)
	existing := fakeKeyFile(t, 31)
	cov2Write(t, path, 0o600, existing)

	if _, err := k.createKeyFile(path); !errors.Is(err, fs.ErrExist) {
		t.Fatalf("createKeyFile over an existing key = %v, want fs.ErrExist", err)
	}
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, existing) {
		t.Fatalf("existing key changed: %q err=%v", got, err)
	}
	assertNoTempFiles(t, k.dir)
	if names := listDirNames(t, k.dir); len(names) != 1 {
		t.Fatalf("keys dir = %v, want only the untouched key", names)
	}
}

func TestCreateKeyFilePropagatesStatError(t *testing.T) {
	k := newAtomicRing(t)
	blocker := filepath.Join(k.dir, "blocker")
	cov2Write(t, blocker, 0o600, []byte("not a directory\n"))

	_, err := k.createKeyFile(filepath.Join(blocker, "master.key"))
	if err == nil {
		t.Fatal("createKeyFile succeeded under a path component that is a file")
	}
	if errors.Is(err, fs.ErrExist) {
		t.Fatalf("ENOTDIR reported as fs.ErrExist: %v", err)
	}
	if !strings.Contains(err.Error(), "blocker") {
		t.Fatalf("error = %v, want it to name the offending path", err)
	}
}

func TestCreateKeyFileTempCreateFailure(t *testing.T) {
	requireUnixPerms(t)
	k := newAtomicRing(t)
	if err := os.Chmod(k.dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(k.dir, 0o700) })

	_, err := k.createKeyFile(k.pathFor(1))
	if err == nil {
		t.Fatal("createKeyFile succeeded in a read-only keys directory")
	}
	if !strings.Contains(err.Error(), "create master key file") {
		t.Fatalf("error = %v, want the temp-file creation diagnosis", err)
	}
	if _, statErr := os.Stat(k.pathFor(1)); !errors.Is(statErr, fs.ErrNotExist) {
		t.Fatalf("failed createKeyFile produced a key file: %v", statErr)
	}
}

func TestCreateKeyFileRenameFailureCleansTemp(t *testing.T) {
	requireUnixPerms(t)
	k := newAtomicRing(t)
	sub := filepath.Join(k.dir, "sub")
	if err := os.Mkdir(sub, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(sub, 0o700) })

	if _, err := k.createKeyFile(filepath.Join(sub, "master.key")); err == nil {
		t.Fatal("createKeyFile renamed into a read-only subdirectory")
	}
	assertNoTempFiles(t, k.dir)
	if names := listDirNames(t, k.dir); len(names) != 1 || names[0] != "sub" {
		t.Fatalf("keys dir = %v, want the temp file cleaned up", names)
	}
}

func TestKeyRingGetLoadsOnDemandAndRefusesUnknownVersions(t *testing.T) {
	k := newAtomicRing(t)
	// Nothing on disk yet: the file-backed ring reports a restorable, version-specific miss.
	assertMissingKey(t, cov2GetErr(t, k, 1), 1, k.pathFor(1))

	cov2Write(t, k.pathFor(1), 0o600, fakeKeyFile(t, 1))
	cv, err := k.get(1)
	if err != nil {
		t.Fatalf("get(1): %v", err)
	}
	if cv.num != 1 || cv.path != k.pathFor(1) || cv.aead == nil {
		t.Fatalf("get(1) = %+v", cv)
	}
	if again, err := k.get(1); err != nil || again != cv {
		t.Fatalf("get(1) second call = %+v, %v, want the cached key", again, err)
	}
	if _, err := k.get(2); err == nil {
		t.Fatal("get(2) succeeded without master.v2.key")
	}

	// The env source is pinned to version 1: any other version is a wiring error, not a miss.
	env := newAtomicRing(t)
	cov2Write(t, env.pathFor(1), 0o600, fakeKeyFile(t, 2))
	envCv, err := env.loadFile(env.pathFor(1), 1)
	if err != nil {
		t.Fatal(err)
	}
	env.envPath, env.envVersion, env.active = env.pathFor(1), envCv, 1
	if got, err := env.get(1); err != nil || got != envCv {
		t.Fatalf("env get(1) = %+v, %v", got, err)
	}
	err = cov2GetErr(t, env, 2)
	var missing *ErrKeyMissing
	if errors.As(err, &missing) {
		t.Fatalf("env ring claims version %d can be restored from backup: %v", missing.Version, err)
	}
	if !strings.Contains(err.Error(), "unknown master key version 2") {
		t.Fatalf("env get(2) = %v, want an unknown-version error", err)
	}
}

// cov2GetErr calls keyRing.get and fails the test when it unexpectedly succeeds.
func cov2GetErr(t *testing.T, k *keyRing, version int) error {
	t.Helper()
	_, err := k.get(version)
	if err == nil {
		t.Fatalf("get(%d) unexpectedly succeeded", version)
	}
	return err
}

func TestRotateFailurePaths(t *testing.T) {
	t.Run("stat_error", func(t *testing.T) {
		t.Setenv("SMUSH_MASTER_KEY_FILE", "")
		blocker := filepath.Join(t.TempDir(), "blocker")
		cov2Write(t, blocker, 0o600, []byte("not a directory\n"))
		k := &keyRing{dir: filepath.Join(blocker, "keys"), files: map[int]*keyVersion{}, active: 1}
		_, err := k.rotate()
		if err == nil {
			t.Fatal("rotate() succeeded although the keys directory is unreadable")
		}
		if errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("rotate() treated an unreadable keys directory as a missing key file: %v", err)
		}
	})
	t.Run("create_failure", func(t *testing.T) {
		requireUnixPerms(t)
		k := newAtomicRing(t)
		cov2Write(t, k.pathFor(1), 0o600, fakeKeyFile(t, 1))
		k.active = 1
		if err := os.Chmod(k.dir, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(k.dir, 0o700) })
		if _, err := k.rotate(); err == nil {
			t.Fatal("rotate() succeeded in a read-only keys directory")
		}
		if _, statErr := os.Stat(k.pathFor(2)); !errors.Is(statErr, fs.ErrNotExist) {
			t.Fatalf("failed rotate() left a key file behind: %v", statErr)
		}
	})
}

func TestSyncDirReportsMissingDirectory(t *testing.T) {
	if err := syncDir(filepath.Join(t.TempDir(), "gone")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("syncDir of a missing directory = %v, want fs.ErrNotExist", err)
	}
	if err := syncDir(t.TempDir()); err != nil {
		t.Fatalf("syncDir of a real directory: %v", err)
	}
}

func TestPermTooOpenModes(t *testing.T) {
	cov2RequireUnixMode(t)
	for _, tc := range []struct {
		mode fs.FileMode
		want bool
	}{
		{0o600, false},
		{0o400, false},
		{0o700, false},
		{0o640, true},
		{0o604, true},
		{0o620, true},
		{0o602, true},
		{0o644, true},
		{0o666, true},
		{fs.ModeDir | 0o777, false}, // directories are guarded by their own 0700 mode, not this check
	} {
		if got := permTooOpen(tc.mode); got != tc.want {
			t.Errorf("permTooOpen(%o) = %v, want %v", tc.mode, got, tc.want)
		}
	}
}

func TestBootstrapFailsWhenStaleTempFileCannotBeRemoved(t *testing.T) {
	dir := t.TempDir()
	keys := filepath.Join(dir, "keys")
	if err := os.Mkdir(keys, 0o700); err != nil {
		t.Fatal(err)
	}
	// A leftover .master-key-* entry that is not a plain file cannot be cleaned up; bootstrap must
	// stop rather than write a key next to a half-cleaned directory.
	stale := filepath.Join(keys, ".master-key-dir")
	if err := os.Mkdir(stale, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stale, "inner"), []byte("fake-inner\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	_, err := Open(testutil.DB(t), dir, testutil.NewClock().Now)
	if err == nil {
		t.Fatal("bootstrap removed nothing and reported success over an uncleanable temp entry")
	}
	if !strings.Contains(err.Error(), "not empty") {
		t.Fatalf("error = %v, want the failed temp cleanup", err)
	}
	if _, statErr := os.Stat(filepath.Join(keys, "master.key")); !errors.Is(statErr, fs.ErrNotExist) {
		t.Fatalf("bootstrap created a key despite the failed cleanup: %v", statErr)
	}
}

func TestBootstrapFromRestoredKeyFailsWhenMarkerIsUnwritable(t *testing.T) {
	dir := t.TempDir()
	keys := filepath.Join(dir, "keys")
	if err := os.Mkdir(keys, 0o700); err != nil {
		t.Fatal(err)
	}
	cov2Write(t, filepath.Join(keys, "master.key"), 0o600, fakeKeyFile(t, 3))
	// The recovered key is readable but its version cannot be recorded durably.
	if err := os.Mkdir(filepath.Join(keys, "VERSION.tmp"), 0o700); err != nil {
		t.Fatal(err)
	}

	_, err := Open(testutil.DB(t), dir, testutil.NewClock().Now)
	if err == nil {
		t.Fatal("bootstrap accepted a keyring whose VERSION marker it could not write")
	}
	if !strings.Contains(err.Error(), "VERSION") {
		t.Fatalf("error = %v, want the marker write failure", err)
	}
	if _, statErr := os.Stat(filepath.Join(keys, "VERSION")); !errors.Is(statErr, fs.ErrNotExist) {
		t.Fatalf("a VERSION marker appeared although the write failed: %v", statErr)
	}
}
