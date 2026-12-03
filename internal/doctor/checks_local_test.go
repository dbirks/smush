package doctor

import (
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/config"
)

// baseOptions returns an Options pointed at an empty, correctly-shaped instance home.
func baseOptions() (Options, *memFS, string) {
	m := newMemFS()
	home := "/instance"
	m.add(home, 0o700)
	m.add(inHome(home, "config"), 0o700)
	m.add(inHome(home, "data"), 0o700)
	m.add(inHome(home, "cache"), 0o700)
	return Options{Home: home, FS: m, Now: func() time.Time { return time.Unix(1800000000, 0).UTC() }}, m, home
}

func testEnv(t *testing.T, o Options) *env {
	t.Helper()
	return newEnv(o)
}

func TestVersionCheck(t *testing.T) {
	tests := []struct {
		name   string
		build  Build
		status string
	}{
		{"stamped release", Build{Version: "1.4.2", Commit: "a1b2c3d", GoVersion: "go1.27.4", GOOS: "linux", GOARCH: "amd64"}, StatusOK},
		{"unstamped build", Build{Version: "0.1.0-dev", Commit: "unknown", GoVersion: "go1.27.4", GOOS: "linux", GOARCH: "amd64"}, StatusWarn},
		{"empty commit", Build{Version: "0.1.0-dev", Commit: "", GoVersion: "go1.27.4", GOOS: "linux", GOARCH: "amd64"}, StatusWarn},
		{"missing version", Build{Version: "", Commit: "a1b2c3d"}, StatusFail},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			o, _, _ := baseOptions()
			o.BuildInfo = func() Build { return tc.build }
			c := wantCheck(t, []Check{versionCheck(testEnv(t, o))}, "version", tc.status)
			if tc.status == StatusOK && !strings.Contains(c.Detail, "1.4.2") {
				t.Fatalf("detail lost the version: %q", c.Detail)
			}
		})
	}
}

func TestConfigCheck(t *testing.T) {
	if got := configCheck(nil); got.Status != StatusOK || got.Remedy != "" {
		t.Fatalf("ok config = %+v", got)
	}
	got := configCheck(errors.New("config: parse /instance/config/server.toml: unknown key(s): tls_ky"))
	if got.Status != StatusFail || !strings.Contains(got.Detail, "tls_ky") {
		t.Fatalf("bad config = %+v", got)
	}
}

func TestDataDirCheck(t *testing.T) {
	options, _, home := baseOptions()
	env := testEnv(t, options)
	ok := wantCheck(t, []Check{env.dataDirCheck(nil)}, "data-dir", StatusOK)
	if !strings.Contains(ok.Detail, inHome(home, "data")) {
		t.Fatalf("detail lost the path: %q", ok.Detail)
	}

	t.Run("missing", func(t *testing.T) {
		o, fs2, h := baseOptions()
		delete(fs2.files, inHome(h, "data"))
		wantCheck(t, []Check{testEnv(t, o).dataDirCheck(nil)}, "data-dir", StatusSkip)
	})

	t.Run("not a directory", func(t *testing.T) {
		o, fs2, h := baseOptions()
		fs2.addFile(inHome(h, "data"), "surprise", 0o600)
		wantCheck(t, []Check{testEnv(t, o).dataDirCheck(nil)}, "data-dir", StatusFail)
	})

	t.Run("unreadable", func(t *testing.T) {
		o, fs2, h := baseOptions()
		fs2.statErr(inHome(h, "data"), errors.New("permission denied"))
		wantCheck(t, []Check{testEnv(t, o).dataDirCheck(nil)}, "data-dir", StatusFail)
	})

	t.Run("loose permissions", func(t *testing.T) {
		o, fs2, h := baseOptions()
		fs2.setMode(inHome(h, "data"), 0o755)
		wantCheck(t, []Check{testEnv(t, o).dataDirCheck(nil)}, "data-dir", StatusWarn)
	})

	t.Run("read only", func(t *testing.T) {
		o, fs2, _ := baseOptions()
		fs2.writable = false
		wantCheck(t, []Check{testEnv(t, o).dataDirCheck(nil)}, "data-dir", StatusFail)
	})

	t.Run("low space", func(t *testing.T) {
		o, fs2, _ := baseOptions()
		fs2.free = gib - 1
		c := wantCheck(t, []Check{testEnv(t, o).dataDirCheck(nil)}, "data-dir", StatusWarn)
		if !strings.Contains(c.Detail, "GiB free") {
			t.Fatalf("detail lost the headroom: %q", c.Detail)
		}
	})

	t.Run("space unknown", func(t *testing.T) {
		o, fs2, _ := baseOptions()
		fs2.freeErr = errors.New("unsupported")
		c := wantCheck(t, []Check{testEnv(t, o).dataDirCheck(nil)}, "data-dir", StatusOK)
		if !strings.Contains(c.Detail, "free space unknown") {
			t.Fatalf("detail should say the space is unknown: %q", c.Detail)
		}
	})

	t.Run("config broken", func(t *testing.T) {
		wantCheck(t, []Check{env.dataDirCheck(errors.New("boom"))}, "data-dir", StatusSkip)
	})
}

func TestKeysCheck(t *testing.T) {
	newKeys := func(t *testing.T, mutate func(Options, *memFS, string)) (Options, string) {
		t.Helper()
		o, m, home := baseOptions()
		m.add(inHome(home, "data", "keys"), 0o700)
		m.addFile(inHome(home, "data", "keys", "VERSION"), "1\n", 0o600)
		m.addFile(inHome(home, "data", "keys", "master.key"), fakeKey, 0o600)
		if mutate != nil {
			mutate(o, m, home)
		}
		return o, inHome(home, "data", "keys")
	}

	t.Run("ok", func(t *testing.T) {
		o, _ := newKeys(t, nil)
		c := wantCheck(t, []Check{testEnv(t, o).keysCheck()}, "keys", StatusOK)
		if strings.Contains(c.Detail, fakeKey) {
			t.Fatalf("detail leaked key material: %q", c.Detail)
		}
	})

	t.Run("no keyring yet", func(t *testing.T) {
		o, m, home := baseOptions()
		_ = home
		_ = m
		wantCheck(t, []Check{testEnv(t, o).keysCheck()}, "keys", StatusSkip)
	})

	t.Run("empty keyring directory", func(t *testing.T) {
		o, m, home := baseOptions()
		m.add(inHome(home, "data", "keys"), 0o700)
		wantCheck(t, []Check{testEnv(t, o).keysCheck()}, "keys", StatusSkip)
	})

	t.Run("loose key permissions", func(t *testing.T) {
		o, _ := newKeys(t, func(_ Options, m *memFS, home string) {
			m.setMode(inHome(home, "data", "keys", "master.key"), 0o644)
		})
		c := wantCheck(t, []Check{testEnv(t, o).keysCheck()}, "keys", StatusFail)
		if strings.Contains(c.Detail, fakeKey) || !strings.Contains(c.Remedy, "chmod 600") {
			t.Fatalf("loose mode should be reported with a chmod remedy: %+v", c)
		}
	})

	t.Run("loose directory mode", func(t *testing.T) {
		o, _ := newKeys(t, func(_ Options, m *memFS, home string) {
			m.setMode(inHome(home, "data", "keys"), 0o755)
		})
		wantCheck(t, []Check{testEnv(t, o).keysCheck()}, "keys", StatusWarn)
	})

	t.Run("version file missing", func(t *testing.T) {
		o, _ := newKeys(t, func(_ Options, m *memFS, home string) {
			delete(m.files, inHome(home, "data", "keys", "VERSION"))
		})
		wantCheck(t, []Check{testEnv(t, o).keysCheck()}, "keys", StatusFail)
	})

	t.Run("version file corrupt", func(t *testing.T) {
		o, _ := newKeys(t, func(_ Options, m *memFS, home string) {
			m.setContent(inHome(home, "data", "keys", "VERSION"), "zero\n")
		})
		wantCheck(t, []Check{testEnv(t, o).keysCheck()}, "keys", StatusFail)
	})

	t.Run("active key missing", func(t *testing.T) {
		o, _ := newKeys(t, func(_ Options, m *memFS, home string) {
			m.setContent(inHome(home, "data", "keys", "VERSION"), "3\n")
			delete(m.files, inHome(home, "data", "keys", "master.key"))
		})
		c := wantCheck(t, []Check{testEnv(t, o).keysCheck()}, "keys", StatusFail)
		if !strings.Contains(c.Detail, "master.v3.key") {
			t.Fatalf("detail should name the missing key file: %q", c.Detail)
		}
	})

	t.Run("rotated keyring ok", func(t *testing.T) {
		o, _ := newKeys(t, func(_ Options, m *memFS, home string) {
			m.setContent(inHome(home, "data", "keys", "VERSION"), "2\n")
			m.addFile(inHome(home, "data", "keys", "master.v2.key"), fakeKey, 0o600)
		})
		wantCheck(t, []Check{testEnv(t, o).keysCheck()}, "keys", StatusOK)
	})

	t.Run("key file too short", func(t *testing.T) {
		o, _ := newKeys(t, func(_ Options, m *memFS, home string) {
			m.setContent(inHome(home, "data", "keys", "master.key"), "a2V5Cg==")
		})
		c := wantCheck(t, []Check{testEnv(t, o).keysCheck()}, "keys", StatusFail)
		if !strings.Contains(c.Detail, "expected 32") {
			t.Fatalf("detail should report the byte count: %q", c.Detail)
		}
	})

	t.Run("environment key source", func(t *testing.T) {
		o, m, _ := baseOptions()
		o.Env = func(k string) string {
			if k == "SMUSH_MASTER_KEY_FILE" {
				return "/run/secrets/master.key"
			}
			return ""
		}
		m.addFile("/run/secrets/master.key", fakeKey, 0o600)
		wantCheck(t, []Check{testEnv(t, o).keysCheck()}, "keys", StatusOK)

		m.files["/run/secrets/master.key"] = memFile{content: fakeKey, mode: 0o640, size: int64(len(fakeKey))}
		wantCheck(t, []Check{testEnv(t, o).keysCheck()}, "keys", StatusFail)

		delete(m.files, "/run/secrets/master.key")
		wantCheck(t, []Check{testEnv(t, o).keysCheck()}, "keys", StatusFail)
	})

}

// fakeKey is a base64 32-byte master key for fixtures. It is not a real secret.
// It is the sequential byte pattern 0x00..0x1f, obviously synthetic.
var fakeKey = func() string {
	b := make([]byte, 32)
	for i := range b {
		b[i] = byte(i)
	}
	return base64.StdEncoding.EncodeToString(b)
}()

// mustOptions is baseOptions for the cases that need no filesystem fixtures.
func mustOptions(t *testing.T) Options {
	t.Helper()
	o, _, _ := baseOptions()
	return o
}

func TestTLSCheck(t *testing.T) {
	base := mustOptions(t)
	notBefore := newEnv(base).now().Add(-30 * 24 * time.Hour)
	far := newEnv(base).now().Add(90 * 24 * time.Hour)

	t.Run("not configured", func(t *testing.T) {
		o := mustOptions(t)
		c := wantCheck(t, []Check{testEnv(t, o).tlsCheck(defaultServerCfg(), nil)}, "tls", StatusSkip)
		if !strings.Contains(c.Remedy, "TLS") {
			t.Fatalf("skip remedy should explain device TLS: %+v", c)
		}
	})

	t.Run("config broken", func(t *testing.T) {
		o := mustOptions(t)
		wantCheck(t, []Check{testEnv(t, o).tlsCheck(defaultServerCfg(), errors.New("bad"))}, "tls", StatusSkip)
	})

	t.Run("cert missing", func(t *testing.T) {
		o := mustOptions(t)
		c := wantCheck(t, []Check{testEnv(t, o).tlsCheck(tlsCfg("/tls/smush.crt", "/tls/smush.key"), nil)}, "tls", StatusFail)
		if !strings.Contains(c.Detail, "no such file") && !strings.Contains(c.Detail, "does not exist") && !strings.Contains(c.Detail, "tls_cert") {
			t.Fatalf("detail should name the missing certificate: %q", c.Detail)
		}
	})

	t.Run("cert unreadable", func(t *testing.T) {
		o, m, _ := baseOptions()
		m.addFile("/tls/smush.crt", "not a pem", 0o600)
		m.addFile("/tls/smush.key", "hidden", 0o600)
		c := wantCheck(t, []Check{testEnv(t, o).tlsCheck(tlsCfg("/tls/smush.crt", "/tls/smush.key"), nil)}, "tls", StatusFail)
		if !strings.Contains(c.Detail, "PEM") {
			t.Fatalf("detail should name the parse failure: %q", c.Detail)
		}
	})

	t.Run("key missing", func(t *testing.T) {
		o, m, _ := baseOptions()
		m.addFile("/tls/smush.crt", testCertPEM(t, notBefore, far, []string{"smush.test"}, nil), 0o600)
		wantCheck(t, []Check{testEnv(t, o).tlsCheck(tlsCfg("/tls/smush.crt", "/tls/smush.key"), nil)}, "tls", StatusFail)
	})

	t.Run("expiring soon", func(t *testing.T) {
		o, m, _ := baseOptions()
		cert := testCertPEM(t, notBefore, nowPlus(o, 3*24*time.Hour), []string{"smush.test"}, nil)
		m.addFile("/tls/smush.crt", cert, 0o600)
		m.addFile("/tls/smush.key", "hidden", 0o600)
		wantCheck(t, []Check{testEnv(t, o).tlsCheck(tlsCfg("/tls/smush.crt", "/tls/smush.key"), nil)}, "tls", StatusWarn)
	})

	t.Run("expired", func(t *testing.T) {
		o, m, _ := baseOptions()
		cert := testCertPEM(t, notBefore, nowPlus(o, -time.Hour), []string{"smush.test"}, nil)
		m.addFile("/tls/smush.crt", cert, 0o600)
		m.addFile("/tls/smush.key", "hidden", 0o600)
		c := wantCheck(t, []Check{testEnv(t, o).tlsCheck(tlsCfg("/tls/smush.crt", "/tls/smush.key"), nil)}, "tls", StatusFail)
		if !strings.Contains(c.Detail, "expired") {
			t.Fatalf("detail should say expired: %q", c.Detail)
		}
	})

	t.Run("no san", func(t *testing.T) {
		o, m, _ := baseOptions()
		cert := testCertPEM(t, notBefore, far, nil, nil)
		m.addFile("/tls/smush.crt", cert, 0o600)
		m.addFile("/tls/smush.key", "hidden", 0o600)
		wantCheck(t, []Check{testEnv(t, o).tlsCheck(tlsCfg("/tls/smush.crt", "/tls/smush.key"), nil)}, "tls", StatusWarn)
	})

	t.Run("ok", func(t *testing.T) {
		o, m, _ := baseOptions()
		cert := testCertPEM(t, notBefore, far, []string{"smush.test"}, nil)
		m.addFile("/tls/smush.crt", cert, 0o644)
		m.addFile("/tls/smush.key", "hidden", 0o600)
		c := wantCheck(t, []Check{testEnv(t, o).tlsCheck(tlsCfg("/tls/smush.crt", "/tls/smush.key"), nil)}, "tls", StatusOK)
		if !strings.Contains(c.Detail, "smush-doctor-test") {
			t.Fatalf("detail should name the certificate subject: %q", c.Detail)
		}
	})

	t.Run("windows skips mode checks", func(t *testing.T) {
		o, m, home := baseOptions()
		m.add(inHome(home, "data", "keys"), 0o755)
		m.addFile(inHome(home, "data", "keys", "VERSION"), "1\n", 0o644)
		m.addFile(inHome(home, "data", "keys", "master.key"), fakeKey, 0o666)
		e := testEnv(t, o)
		e.goos = "windows"
		wantCheck(t, []Check{e.keysCheck()}, "keys", StatusOK)
	})
}

func nowPlus(o Options, d time.Duration) time.Time {
	e := newEnv(o)
	return e.now().Add(d)
}

func defaultServerCfg() config.Server { return config.Server{} }
func tlsCfg(cert, key string) config.Server {
	return config.Server{TLSCert: cert, TLSKey: key}
}
