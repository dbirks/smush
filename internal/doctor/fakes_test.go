package doctor

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"database/sql"
	"encoding/pem"
	"errors"
	"io/fs"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

// memFile is one entry of the in-memory filesystem.
type memFile struct {
	content string
	mode    fs.FileMode
	isDir   bool
	size    int64
	err     error // statErr makes Stat fail for this path
}

// memFS is the deterministic fileSystem used by every table test.
type memFS struct {
	files    map[string]memFile
	free     uint64
	freeErr  error
	writable bool
	wd       string
}

func newMemFS() *memFS {
	return &memFS{files: map[string]memFile{}, writable: true, free: 500 * gib, wd: "/repo"}
}

func (m *memFS) add(dir string, mode fs.FileMode) {
	m.files[dir] = memFile{mode: mode, isDir: true}
}

// set mutates one stored entry (map values are not addressable).
func (m *memFS) set(path string, f func(*memFile)) {
	v := m.files[path]
	f(&v)
	m.files[path] = v
}

func (m *memFS) setMode(path string, mode fs.FileMode) {
	m.set(path, func(v *memFile) { v.mode = mode })
}

func (m *memFS) setContent(path, content string) {
	m.set(path, func(v *memFile) {
		v.content = content
		v.size = int64(len(content))
	})
}

func (m *memFS) statErr(path string, err error) {
	m.set(path, func(v *memFile) { v.err = err })
}

func (m *memFS) addFile(path, content string, mode fs.FileMode) {
	m.files[path] = memFile{content: content, mode: mode, size: int64(len(content))}
}

func (m *memFS) Stat(name string) (fs.FileInfo, error) {
	f, ok := m.files[name]
	if ok && f.err != nil {
		return nil, f.err
	}
	if !ok {
		return nil, &fs.PathError{Op: "stat", Path: name, Err: fs.ErrNotExist}
	}
	return memInfo{name: filepath.Base(name), mode: f.mode, size: f.size, dir: f.isDir}, nil
}

func (m *memFS) ReadFile(name string) ([]byte, error) {
	f, ok := m.files[name]
	if ok && f.err != nil {
		return nil, f.err
	}
	if !ok || f.isDir {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}
	return []byte(f.content), nil
}

func (m *memFS) ReadDir(name string) ([]fs.DirEntry, error) {
	prefix := strings.TrimSuffix(name, "/") + "/"
	var names []string
	for p, f := range m.files {
		if f.err != nil || p == name || !strings.HasPrefix(p, prefix) {
			continue
		}
		rest := strings.TrimPrefix(p, prefix)
		if rest == "" || strings.Contains(rest, "/") {
			continue
		}
		names = append(names, rest)
	}
	if len(names) == 0 {
		if _, ok := m.files[name]; !ok {
			return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
		}
		return nil, nil
	}
	sort.Strings(names)
	out := make([]fs.DirEntry, 0, len(names))
	for _, n := range names {
		f := m.files[prefix+n]
		out = append(out, memEntry{name: n, dir: f.isDir})
	}
	return out, nil
}

func (m *memFS) CreateTemp(dir, _ string) (*os.File, error) {
	if !m.writable {
		return nil, &fs.PathError{Op: "create", Path: dir, Err: errors.New("permission denied")}
	}
	for _, p := range []string{filepath.Join(dir, ".doctor-probe-test")} {
		if f, ok := m.files[p]; ok && f.err != nil {
			return nil, f.err
		}
	}
	return os.CreateTemp(tempDir, "smush-doctor-*")
}

func (m *memFS) Remove(name string) error {
	if _, ok := m.files[name]; ok {
		delete(m.files, name)
	}
	return nil
}

func (m *memFS) VolumeFree(string) (uint64, error) { return m.free, m.freeErr }
func (m *memFS) Getwd() (string, error)            { return m.wd, nil }

// tempDir is the scratch directory the writability probe may use; tests never inspect it.
var tempDir = os.TempDir()

type memInfo struct {
	name string
	mode fs.FileMode
	size int64
	dir  bool
}

func (i memInfo) Name() string       { return i.name }
func (i memInfo) Size() int64        { return i.size }
func (i memInfo) Mode() fs.FileMode  { return i.mode }
func (i memInfo) ModTime() time.Time { return time.Unix(0, 0) }
func (i memInfo) IsDir() bool        { return i.dir }
func (i memInfo) Sys() any           { return nil }

type memEntry struct {
	name string
	dir  bool
}

func (e memEntry) Name() string               { return e.name }
func (e memEntry) IsDir() bool                { return e.dir }
func (e memEntry) Type() fs.FileMode          { return fs.ModeDir }
func (e memEntry) Info() (fs.FileInfo, error) { return memInfo{name: e.name, dir: e.dir}, nil }

// fakeDB is a dbHandle whose answers are fixed per query keyword.
type fakeDB struct {
	scalars   map[string]string // keyed by the PRAGMA name
	scalarErr error
	columns   []string
	colErr    error
	rows      [][]string
	closed    *bool
}

func (d *fakeDB) Scalar(_ context.Context, query string, _ ...any) (string, bool, error) {
	if d.scalarErr != nil {
		return "", false, d.scalarErr
	}
	name := query
	if i := strings.LastIndex(query, " "); i >= 0 {
		name = query[i+1:]
	}
	v, ok := d.scalars[name]
	return v, ok, nil
}

func (d *fakeDB) Rows(_ context.Context, _ string, _ ...any) ([][]string, error) {
	if d.colErr != nil {
		return nil, d.colErr
	}
	return d.rows, nil
}

func (d *fakeDB) Column(_ context.Context, _ string, _ ...any) ([]string, error) {
	if d.colErr != nil {
		return nil, d.colErr
	}
	return d.columns, nil
}

func (d *fakeDB) SQL() *sql.DB { return nil }

func (d *fakeDB) Close() error {
	if d.closed != nil {
		*d.closed = true
	}
	return nil
}

// testCertPEM builds a self-signed certificate with fake identity values and the requested lifetime.
func testCertPEM(t *testing.T, notBefore, notAfter time.Time, dns []string, ips []string) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "smush-doctor-test"},
		NotBefore:    notBefore,
		NotAfter:     notAfter,
		DNSNames:     dns,
	}
	for _, ip := range ips {
		tmpl.IPAddresses = append(tmpl.IPAddresses, net.ParseIP(ip))
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

// find looks one check up by id.
func find(t *testing.T, checks []Check, id string) Check {
	t.Helper()
	for _, c := range checks {
		if c.ID == id {
			return c
		}
	}
	t.Fatalf("check %q missing from %v", id, ids(checks))
	return Check{}
}

func ids(cs []Check) []string {
	out := make([]string, 0, len(cs))
	for _, c := range cs {
		out = append(out, c.ID)
	}
	return out
}

// wantCheck asserts one check's status and that the remedy is present whenever it is not ok.
func wantCheck(t *testing.T, cs []Check, id, status string) Check {
	t.Helper()
	c := find(t, cs, id)
	if c.Status != status {
		t.Fatalf("check %s: status = %s, want %s (detail %q)", c.ID, c.Status, status, c.Detail)
	}
	if c.Title == "" {
		t.Fatalf("check %s: empty title", c.ID)
	}
	if status != StatusOK && status != StatusSkip && c.Remedy == "" {
		t.Fatalf("check %s: status %s must carry a remedy", c.ID, status)
	}
	if c.Status == StatusOK && c.Remedy != "" {
		t.Fatalf("check %s: ok check carries remedy %q", c.ID, c.Remedy)
	}
	return c
}

// inHome builds the paths a ResolvePaths(home) run would produce, for fixture keys.
func inHome(home string, parts ...string) string {
	return filepath.Join(append([]string{home}, parts...)...)
}
