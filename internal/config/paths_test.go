package config

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// withEnv sets environment variables for the duration of the test (t.Setenv restores them). An empty value
// means "unset": config treats an empty variable as absent.
func withEnv(t *testing.T, env map[string]string) {
	t.Helper()
	for k, v := range env {
		t.Setenv(k, v)
	}
}

func TestResolvePathsSMUSHHome(t *testing.T) {
	withEnv(t, map[string]string{"SMUSH_HOME": "/srv/smush"})
	p, err := ResolvePaths("")
	if err != nil {
		t.Fatalf("ResolvePaths: %v", err)
	}
	want := Paths{
		Config: filepath.Join("/srv/smush", "config"),
		Data:   filepath.Join("/srv/smush", "data"),
		Cache:  filepath.Join("/srv/smush", "cache"),
	}
	if p != want {
		t.Fatalf("ResolvePaths = %+v, want %+v", p, want)
	}
}

func TestResolvePathsHomeArgumentWins(t *testing.T) {
	withEnv(t, map[string]string{"SMUSH_HOME": "/srv/ignored"})
	p, err := ResolvePaths("/tmp/other-home")
	if err != nil {
		t.Fatalf("ResolvePaths: %v", err)
	}
	if p.Data != filepath.Join("/tmp/other-home", "data") {
		t.Fatalf("Data = %q, want the home argument to win over SMUSH_HOME", p.Data)
	}
}

func TestResolvePathsRelativeHomeIsAbsolutized(t *testing.T) {
	withEnv(t, map[string]string{"SMUSH_HOME": "smushdata"})
	p, err := ResolvePaths("")
	if err != nil {
		t.Fatalf("ResolvePaths: %v", err)
	}
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(wd, "smushdata", "data"); !filepath.IsAbs(p.Data) || p.Data != want {
		t.Fatalf("Data = %q, want %q", p.Data, want)
	}
}

func TestResolvePathsHomeExpansion(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("os.UserHomeDir uses USERPROFILE on Windows")
	}
	home := t.TempDir()
	withEnv(t, map[string]string{"HOME": home, "SMUSH_HOME": "~/instances/one"})
	p, err := ResolvePaths("")
	if err != nil {
		t.Fatalf("ResolvePaths: %v", err)
	}
	if want := filepath.Join(home, "instances", "one", "data"); p.Data != want {
		t.Fatalf("Data = %q, want %q", p.Data, want)
	}
}

func TestResolvePathsXDG(t *testing.T) {
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		t.Skip("the XDG layout does not apply here")
	}
	home := t.TempDir()
	withEnv(t, map[string]string{
		"HOME":            home,
		"SMUSH_HOME":      "",
		"XDG_CONFIG_HOME": filepath.Join(home, "cfg"),
		"XDG_DATA_HOME":   filepath.Join(home, "var"),
		"XDG_CACHE_HOME":  filepath.Join(home, "cache-dir"),
	})
	p, err := resolvePaths("linux", "")
	if err != nil {
		t.Fatalf("resolvePaths: %v", err)
	}
	want := Paths{
		Config: filepath.Join(home, "cfg", "smush"),
		Data:   filepath.Join(home, "var", "smush"),
		Cache:  filepath.Join(home, "cache-dir", "smush"),
	}
	if p != want {
		t.Fatalf("resolvePaths = %+v, want %+v", p, want)
	}
}

func TestResolvePathsXDGDefaults(t *testing.T) {
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		t.Skip("the XDG layout does not apply here")
	}
	home := t.TempDir()
	withEnv(t, map[string]string{
		"HOME":            home,
		"XDG_CONFIG_HOME": "",
		"XDG_DATA_HOME":   "",
		"XDG_CACHE_HOME":  "",
	})
	p, err := resolvePaths("linux", "")
	if err != nil {
		t.Fatalf("resolvePaths: %v", err)
	}
	want := Paths{
		Config: filepath.Join(home, ".config", "smush"),
		Data:   filepath.Join(home, ".local", "share", "smush"),
		Cache:  filepath.Join(home, ".cache", "smush"),
	}
	if p != want {
		t.Fatalf("resolvePaths = %+v, want %+v", p, want)
	}
}

func TestResolvePathsRelativeXDGIgnored(t *testing.T) {
	home := t.TempDir()
	withEnv(t, map[string]string{
		"HOME":            home,
		"XDG_CONFIG_HOME": "",
		"XDG_DATA_HOME":   "relative/path",
		"XDG_CACHE_HOME":  "",
	})
	p, err := resolvePaths("linux", "")
	if err != nil {
		t.Fatalf("resolvePaths: %v", err)
	}
	if want := filepath.Join(home, ".local", "share", "smush"); p.Data != want {
		t.Fatalf("Data = %q, want the XDG default %q for a relative XDG_DATA_HOME", p.Data, want)
	}
}

func TestResolvePathsDarwin(t *testing.T) {
	home := t.TempDir()
	withEnv(t, map[string]string{"HOME": home, "SMUSH_HOME": "", "XDG_CACHE_HOME": ""})
	p, err := resolvePaths("darwin", "")
	if err != nil {
		t.Fatalf("resolvePaths: %v", err)
	}
	base := filepath.Join(home, "Library", "Application Support", "Smush")
	want := Paths{
		Config: filepath.Join(base, "config"),
		Data:   filepath.Join(base, "data"),
		Cache:  filepath.Join(home, "Library", "Caches", "Smush"),
	}
	if p != want {
		t.Fatalf("resolvePaths = %+v, want %+v", p, want)
	}
}

func TestResolvePathsWindows(t *testing.T) {
	appData := filepath.Join("C:", "Users", "dev", "AppData", "Roaming")
	local := filepath.Join("C:", "Users", "dev", "AppData", "Local")
	withEnv(t, map[string]string{"SMUSH_HOME": "", "AppData": appData, "LocalAppData": local})
	p, err := resolvePaths("windows", "")
	if err != nil {
		t.Fatalf("resolvePaths: %v", err)
	}
	want := Paths{
		Config: filepath.Join(appData, "Smush", "config"),
		Data:   filepath.Join(local, "Smush", "data"),
		Cache:  filepath.Join(local, "Smush", "cache"),
	}
	if p != want {
		t.Fatalf("resolvePaths = %+v, want %+v", p, want)
	}
}

func TestEnsureAndDerivedPaths(t *testing.T) {
	root := filepath.Join(t.TempDir(), "instance")
	p := Paths{
		Config: filepath.Join(root, "config"),
		Data:   filepath.Join(root, "data"),
		Cache:  filepath.Join(root, "cache"),
	}
	if err := p.Ensure(); err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	for _, d := range []string{p.Config, p.Data, p.Cache} {
		fi, err := os.Stat(d)
		if err != nil {
			t.Fatalf("stat %s: %v", d, err)
		}
		if !fi.IsDir() {
			t.Fatalf("%s is not a directory", d)
		}
		if runtime.GOOS != "windows" {
			if perm := fi.Mode().Perm(); perm != 0700 {
				t.Fatalf("%s mode = %o, want 700", d, perm)
			}
		}
	}
	if err := p.Ensure(); err != nil {
		t.Fatalf("Ensure (second call): %v", err)
	}
	checks := map[string][2]string{
		"DBPath":         {p.DBPath(), filepath.Join(p.Data, "smush.db")},
		"ObjectsDir":     {p.ObjectsDir(), filepath.Join(p.Data, "objects")},
		"KeysDir":        {p.KeysDir(), filepath.Join(p.Data, "keys")},
		"AdminTokenFile": {p.AdminTokenFile(), filepath.Join(p.Config, "admin-token")},
	}
	for name, got := range checks {
		if got[0] != got[1] {
			t.Fatalf("%s = %q, want %q", name, got[0], got[1])
		}
	}
}
