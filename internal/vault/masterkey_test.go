package vault

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/dbirks/smush/internal/httpx"
)

const fakeKeyPath = "/var/lib/smush/keys/master.v3.key"

// TestErrKeyMissingIsClientSafe pins the leak fix: the error text the API can see names the key
// version only, never the master-key file path, while the path stays available for log lines.
func TestErrKeyMissingIsClientSafe(t *testing.T) {
	e := &ErrKeyMissing{Version: 3, Path: fakeKeyPath}

	if strings.Contains(e.Error(), fakeKeyPath) || strings.Contains(e.Error(), "master.v3.key") {
		t.Fatalf("Error() = %q, want no key file path", e.Error())
	}
	if !strings.Contains(e.Error(), "version 3") {
		t.Fatalf("Error() = %q, want the key version", e.Error())
	}
	if e.Path != fakeKeyPath {
		t.Fatalf("Path = %q, want it kept for logging", e.Path)
	}
	if !strings.Contains(e.Detail(), fakeKeyPath) {
		t.Fatalf("Detail() = %q, want the path for operator output", e.Detail())
	}

	// httpx.WriteError renders whatever errors.As finds in the chain, so that Problem must be
	// path-free too and must not degrade to the generic INTERNAL text.
	var p *httpx.Problem
	if !errors.As(error(e), &p) {
		t.Fatalf("errors.As found no *httpx.Problem in %v", e)
	}
	if strings.Contains(p.Message, fakeKeyPath) || strings.Contains(p.Message, "keys/") {
		t.Fatalf("problem message %q, want no key file path", p.Message)
	}
	if p.Code == httpx.CodeInternal {
		t.Fatalf("problem code = %s, want a specific code", p.Code)
	}
	// A code outside httpx's map renders as a 500, so require a mapped, non-500 status.
	if status := httpx.Status(p.Code); status == http.StatusInternalServerError {
		t.Fatalf("problem code %s maps to %d, want a mapped non-500 status", p.Code, status)
	}
	if !strings.Contains(p.Message, "version 3") {
		t.Fatalf("problem message %q, want the key version", p.Message)
	}
}

// TestLoadFileMissingKeyDoesNotLeakPath proves the error produced by the real code path is the
// client-safe one.
func TestLoadFileMissingKeyDoesNotLeakPath(t *testing.T) {
	dir := t.TempDir()
	k := &keyRing{dir: dir, files: map[int]*keyVersion{}}
	path := k.pathFor(7)

	_, err := k.loadFile(path, 7)
	var missing *ErrKeyMissing
	if !errors.As(err, &missing) {
		t.Fatalf("loadFile error = %v, want ErrKeyMissing", err)
	}
	if missing.Version != 7 || missing.Path != path {
		t.Fatalf("missing key = %+v, want version 7 and the file path", missing)
	}
	if strings.Contains(err.Error(), dir) {
		t.Fatalf("error text %q leaks the key directory", err.Error())
	}
}
