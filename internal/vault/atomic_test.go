package vault

import (
	"encoding/base64"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// fakeKeyBytes returns deterministic, obviously fake key material so the atomic-write tests never
// touch a real key.
func fakeKeyBytes(seed byte) []byte {
	raw := make([]byte, keyLen)
	for i := range raw {
		raw[i] = seed + byte(i)
	}
	return raw
}

// fakeKeyFile returns the on-disk encoding (base64 + newline) of a fake master key.
func fakeKeyFile(t *testing.T, seed byte) []byte {
	t.Helper()
	return append([]byte(base64.StdEncoding.EncodeToString(fakeKeyBytes(seed))), '\n')
}

// newAtomicRing returns a file-backed keyRing over a fresh keys directory. The env key source is
// cleared so writeFileAtomic — the file-backed writer — is the code under test.
func newAtomicRing(t *testing.T) *keyRing {
	t.Helper()
	t.Setenv("SMUSH_MASTER_KEY_FILE", "")
	dir := t.TempDir()
	keys := filepath.Join(dir, "keys")
	if err := os.MkdirAll(keys, 0o700); err != nil {
		t.Fatal(err)
	}
	return &keyRing{dir: keys, files: map[int]*keyVersion{}}
}

func listDirNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir %s: %v", dir, err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// assertNoTempFiles pins the promise that a failed atomic write leaves no temp file behind.
func assertNoTempFiles(t *testing.T, dir string) {
	t.Helper()
	for _, n := range listDirNames(t, dir) {
		if strings.HasSuffix(n, ".tmp") {
			t.Fatalf("atomic write left temp file %s behind in %s", n, dir)
		}
	}
}

// requireUnixPerms skips the cases that depend on a read-only directory being unwritable.
func requireUnixPerms(t *testing.T) {
	t.Helper()
	switch runtime.GOOS {
	case "windows", "js", "plan9":
		t.Skip("test needs unix permission bits")
	}
	if os.Geteuid() == 0 {
		t.Skip("running as root: directory permission bits are not enforced")
	}
}

// TestWriteFileAtomicWritesSecretFileAtomically covers the success path: the new bytes land, the
// file stays 0600 (so readGuarded still accepts it) and no temp file survives the rename.
func TestWriteFileAtomicWritesSecretFileAtomically(t *testing.T) {
	k := newAtomicRing(t)
	path := k.pathFor(1)

	if err := k.writeFileAtomic(path, fakeKeyFile(t, 1)); err != nil {
		t.Fatalf("first writeFileAtomic: %v", err)
	}
	rewritten := fakeKeyFile(t, 7)
	if err := k.writeFileAtomic(path, rewritten); err != nil {
		t.Fatalf("second writeFileAtomic: %v", err)
	}

	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(rewritten) {
		t.Fatalf("key file = %q, want the rewritten bytes", got)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		t.Fatalf("key file mode = %o, want 0600", perm)
	}
	assertNoTempFiles(t, k.dir)

	// The written file is still a loadable key, i.e. the atomic write did not truncate or corrupt it.
	if _, err := k.loadFile(path, 1); err != nil {
		t.Fatalf("loadFile after atomic write: %v", err)
	}
}

// TestWriteFileAtomicTightensPreexistingTempMode proves the explicit chmod after create: a temp
// file left over from an earlier crash with open permissions must not decide the mode of the key.
func TestWriteFileAtomicTightensPreexistingTempMode(t *testing.T) {
	requireUnixPerms(t)
	k := newAtomicRing(t)
	path := k.pathFor(1)
	tmp := path + ".tmp"

	if err := os.WriteFile(tmp, []byte("stale\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(tmp, 0o666); err != nil {
		t.Fatal(err)
	}
	if err := k.writeFileAtomic(path, fakeKeyFile(t, 3)); err != nil {
		t.Fatalf("writeFileAtomic over a pre-existing temp file: %v", err)
	}

	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		t.Fatalf("key file mode = %o, want 0600 despite the 0666 temp file", perm)
	}
	assertNoTempFiles(t, k.dir)
}

// TestWriteFileAtomicReadOnlyDirKeepsOldKeyIntact: a keys directory that cannot be written must
// fail the write, leave the previous key untouched and leave no temp file behind.
func TestWriteFileAtomicReadOnlyDirKeepsOldKeyIntact(t *testing.T) {
	requireUnixPerms(t)
	k := newAtomicRing(t)
	path := k.pathFor(1)

	old := fakeKeyFile(t, 1)
	if err := k.writeFileAtomic(path, old); err != nil {
		t.Fatalf("writeFileAtomic: %v", err)
	}

	if err := os.Chmod(k.dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(k.dir, 0o700) })

	err := k.writeFileAtomic(path, fakeKeyFile(t, 9))
	if err == nil {
		t.Fatal("writeFileAtomic succeeded in a read-only keys directory")
	}
	if !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("error = %v, want a permission failure", err)
	}
	if got, rerr := os.ReadFile(path); rerr != nil || string(got) != string(old) {
		t.Fatalf("old key changed after a failed write: %q, %v", got, rerr)
	}
	assertNoTempFiles(t, k.dir)
	if _, lerr := k.loadFile(path, 1); lerr != nil {
		t.Fatalf("loadFile after a failed write: %v", lerr)
	}
}

// TestWriteFileAtomicMissingParentCreatesNothing covers a keys directory that vanished (or was
// never created): the write fails with ENOENT and nothing is created on the way.
func TestWriteFileAtomicMissingParentCreatesNothing(t *testing.T) {
	k := newAtomicRing(t)
	path := k.pathFor(1)
	old := fakeKeyFile(t, 1)
	if err := k.writeFileAtomic(path, old); err != nil {
		t.Fatalf("writeFileAtomic: %v", err)
	}
	before := listDirNames(t, k.dir)

	missing := filepath.Join(k.dir, "gone", "master.key")
	if err := k.writeFileAtomic(missing, fakeKeyFile(t, 9)); err == nil {
		t.Fatal("writeFileAtomic succeeded under a missing parent directory")
	} else if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("error = %v, want fs.ErrNotExist", err)
	}

	if _, err := os.Stat(filepath.Dir(missing)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("failed atomic write created the parent directory: %v", err)
	}
	if got, rerr := os.ReadFile(path); rerr != nil || string(got) != string(old) {
		t.Fatalf("existing key changed after a failed write: %q, %v", got, rerr)
	}
	if after := listDirNames(t, k.dir); strings.Join(after, ",") != strings.Join(before, ",") {
		t.Fatalf("keys dir changed: %v, want %v", after, before)
	}
	assertNoTempFiles(t, k.dir)
}

// TestWriteFileAtomicRenameFailureRemovesTemp covers the last step of the write: when the rename
// over the destination fails, the temp file must be cleaned up and the destination untouched.
// A directory in the destination's place makes os.Rename fail deterministically.
func TestWriteFileAtomicRenameFailureRemovesTemp(t *testing.T) {
	k := newAtomicRing(t)
	path := k.versionPath()
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(path, "sentinel")
	if err := os.WriteFile(sentinel, []byte("old version marker\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	err := k.writeFileAtomic(path, fakeKeyFile(t, 3))
	if err == nil {
		t.Fatal("writeFileAtomic replaced a destination it cannot rename over")
	}
	if !strings.Contains(err.Error(), "replace") {
		t.Fatalf("error = %v, want the rename-stage failure (replace ...)", err)
	}
	assertNoTempFiles(t, k.dir)
	if names := listDirNames(t, path); len(names) != 1 || names[0] != "sentinel" {
		t.Fatalf("destination contents = %v, want the sentinel untouched", names)
	}
}

// TestWriteVersionFailureKeepsActiveVersion drives the real caller: a keys directory that cannot
// be written keeps the previous VERSION marker (so the ring still opens on the old active key),
// and the marker write succeeds again once the directory is writable.
func TestWriteVersionFailureKeepsActiveVersion(t *testing.T) {
	requireUnixPerms(t)
	k := newAtomicRing(t)
	if err := k.writeFileAtomic(k.pathFor(1), fakeKeyFile(t, 1)); err != nil {
		t.Fatal(err)
	}
	if err := k.writeVersion(1); err != nil {
		t.Fatalf("writeVersion(1): %v", err)
	}

	if err := os.Chmod(k.dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(k.dir, 0o700) })

	if err := k.writeVersion(2); err == nil {
		t.Fatal("writeVersion(2) succeeded in a read-only keys directory")
	}
	if n, err := k.readVersion(); err != nil || n != 1 {
		t.Fatalf("readVersion after a failed write = (%d, %v), want (1, nil)", n, err)
	}
	assertNoTempFiles(t, k.dir)

	if err := os.Chmod(k.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := k.writeVersion(2); err != nil {
		t.Fatalf("writeVersion(2) after restoring permissions: %v", err)
	}
	if n, err := k.readVersion(); err != nil || n != 2 {
		t.Fatalf("readVersion after recovery = (%d, %v), want (2, nil)", n, err)
	}
	assertNoTempFiles(t, k.dir)
}
