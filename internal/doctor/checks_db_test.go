package doctor

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func dbOptions(t *testing.T, fake *fakeDB, applied []string, size int64) Options {
	t.Helper()
	o, m, home := baseOptions()
	m.addFile(inHome(home, "data", "smush.db"), strings.Repeat("x", int(size/64)), 0o600)
	if size > 0 {
		m.set(inHome(home, "data", "smush.db"), func(v *memFile) { v.size = size })
	}
	fake.columns = applied
	o.OpenDB = func(context.Context, string) (dbHandle, error) { return fake, nil }
	o.Migrations = func() ([]string, error) { return []string{"001_init", "002_appconfig_unique", "003_app_logs"}, nil }
	return o
}

func TestDBCheck(t *testing.T) {
	all := []string{"001_init", "002_appconfig_unique", "003_app_logs"}

	tests := []struct {
		name     string
		db       *fakeDB
		size     int64
		want     string
		deep     bool
		contains string
	}{
		{
			name: "healthy small database",
			db:   &fakeDB{scalars: map[string]string{"integrity_check": "ok"}, columns: all},
			size: 4096, want: StatusOK, contains: "PRAGMA integrity_check ok; schema 003_app_logs (3 migration(s) applied)",
		},
		{
			name: "large database gets quick_check",
			db:   &fakeDB{scalars: map[string]string{"quick_check": "ok"}, columns: all},
			size: maxIntegrityBytes + 1, want: StatusOK, contains: "PRAGMA quick_check ok",
		},
		{
			name: "deep check on a large database",
			db:   &fakeDB{scalars: map[string]string{"integrity_check": "ok"}, columns: all},
			size: maxIntegrityBytes + 1, want: StatusOK, deep: true, contains: "PRAGMA integrity_check ok",
		},
		{
			name: "integrity damage",
			db:   &fakeDB{scalars: map[string]string{"integrity_check": "Error: no such collation sequence: rune"}, columns: all},
			size: 4096, want: StatusFail, contains: "PRAGMA integrity_check: Error",
		},
		{
			name: "pending migrations",
			db:   &fakeDB{scalars: map[string]string{"integrity_check": "ok"}, columns: all[:1]},
			size: 4096, want: StatusWarn, contains: "2 of 3 migrations pending",
		},
		{
			name: "database is newer than the binary",
			db:   &fakeDB{scalars: map[string]string{"integrity_check": "ok"}, columns: append(append([]string{}, all...), "999_future")},
			size: 4096, want: StatusFail, contains: "999_future",
		},
		{
			name: "no schema table",
			db:   &fakeDB{scalars: map[string]string{"integrity_check": "ok"}, colErr: errors.New("no such table: schema_migrations")},
			size: 4096, want: StatusFail, contains: "no schema_migrations table",
		},
		{
			name: "pragma query fails",
			db:   &fakeDB{scalarErr: errors.New("database is locked")},
			size: 4096, want: StatusFail, contains: "database is locked",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			o := dbOptions(t, tc.db, tc.db.columns, tc.size)
			o.Deep = tc.deep
			c := wantCheck(t, []Check{testEnv(t, o).dbCheckOnly(context.Background(), nil)}, "db", tc.want)
			if !strings.Contains(c.Detail, tc.contains) {
				t.Fatalf("detail = %q, want substring %q", c.Detail, tc.contains)
			}
		})
	}

	t.Run("no database yet", func(t *testing.T) {
		o, _, _ := baseOptions()
		wantCheck(t, []Check{dbOnly(t, o)}, "db", StatusSkip)
	})

	t.Run("unreadable database file", func(t *testing.T) {
		o, m, home := baseOptions()
		m.addFile(inHome(home, "data", "smush.db"), "x", 0o600)
		m.statErr(inHome(home, "data", "smush.db"), errors.New("permission denied"))
		wantCheck(t, []Check{dbOnly(t, o)}, "db", StatusFail)
	})

	t.Run("open fails", func(t *testing.T) {
		o, m, home := baseOptions()
		m.addFile(inHome(home, "data", "smush.db"), "x", 0o600)
		o.OpenDB = func(context.Context, string) (dbHandle, error) {
			return nil, errors.New("unable to open database file")
		}
		c := wantCheck(t, []Check{dbOnly(t, o)}, "db", StatusFail)
		if !strings.Contains(c.Detail, "unable to open database file") {
			t.Fatalf("detail = %q", c.Detail)
		}
	})

	t.Run("config error", func(t *testing.T) {
		o, _, _ := baseOptions()
		wantCheck(t, []Check{dbOnlyErr(t, o)}, "db", StatusSkip)
	})

	t.Run("handle is closed again", func(t *testing.T) {
		o, m, home := baseOptions()
		m.addFile(inHome(home, "data", "smush.db"), "x", 0o600)
		closed := false
		o.OpenDB = func(context.Context, string) (dbHandle, error) {
			return &fakeDB{scalars: map[string]string{"integrity_check": "ok"}, columns: all, closed: &closed}, nil
		}
		o = offline(o)
		Run(context.Background(), o)
		if !closed {
			t.Fatal("Run leaked the database handle")
		}
	})
}

// dbOnly runs the db check with the default openers, for the paths that need no injected handle.
func dbOnly(t *testing.T, o Options) Check {
	t.Helper()
	c, db := newEnv(o).dbCheck(context.Background(), nil)
	if db != nil {
		_ = db.Close()
	}
	return c
}

func dbOnlyErr(t *testing.T, o Options) Check {
	t.Helper()
	c, db := newEnv(o).dbCheck(context.Background(), errors.New("bad config"))
	if db != nil {
		_ = db.Close()
	}
	return c
}

// dbCheckOnly is the single-check form used by the table above.
func (e *env) dbCheckOnly(ctx context.Context, cfgErr error) Check {
	c, db := e.dbCheck(ctx, cfgErr)
	if db != nil {
		_ = db.Close()
	}
	return c
}

// offline keeps Run from touching the network in tests: the health probe gets a canned answer and the
// OCI probe is stubbed, so no subprocess or socket is involved.
func offline(o Options) Options {
	o.OCIAvailable = func(context.Context) error { return errors.New("podman not found") }
	o.HTTP = &http.Client{Transport: roundTrip(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusServiceUnavailable, Body: http.NoBody, Header: http.Header{}}, nil
	})}
	return o
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func providerOptions(t *testing.T, list []provider) Options {
	t.Helper()
	o, _, _ := baseOptions()
	o.OpenDB = func(context.Context, string) (dbHandle, error) {
		return &fakeDB{scalars: map[string]string{"integrity_check": "ok"}, columns: []string{"001_init"}}, nil
	}
	o.Providers = func(context.Context, dbHandle) ([]provider, error) { return list, nil }
	return o
}

func TestProviderCheck(t *testing.T) {
	t.Run("none configured", func(t *testing.T) {
		o := providerOptions(t, nil)
		c := wantCheck(t, []Check{newEnv(o).providerCheck(context.Background(), &fakeDB{}, nil)}, "providers", StatusOK)
		if c.Detail != "0 configured" {
			t.Fatalf("detail = %q", c.Detail)
		}
	})

	t.Run("counted without network", func(t *testing.T) {
		o := providerOptions(t, []provider{{Alias: "home-llm", Kind: "llm", BaseURL: "https://llm.lan:8443/v1"}})
		c := wantCheck(t, []Check{newEnv(o).providerCheck(context.Background(), &fakeDB{}, nil)}, "providers", StatusOK)
		if !strings.Contains(c.Detail, "1 configured") || !strings.Contains(c.Detail, "home-llm(llm)") {
			t.Fatalf("detail = %q", c.Detail)
		}
		if strings.Contains(c.Detail, "https://") {
			t.Fatalf("detail should not echo base URLs: %q", c.Detail)
		}
		if strings.Contains(c.Detail, "--network") == false {
			t.Fatal("detail should point at --network")
		}
	})

	t.Run("no database", func(t *testing.T) {
		o, _, _ := baseOptions()
		wantCheck(t, []Check{newEnv(o).providerCheck(context.Background(), nil, nil)}, "providers", StatusSkip)
	})

	t.Run("registry unreadable", func(t *testing.T) {
		o, _, _ := baseOptions()
		o.Providers = func(context.Context, dbHandle) ([]provider, error) {
			return nil, errors.New("no such table: providers")
		}
		wantCheck(t, []Check{newEnv(o).providerCheck(context.Background(), &fakeDB{}, nil)}, "providers", StatusFail)
	})

	t.Run("network probes answer", func(t *testing.T) {
		var got []string
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			got = append(got, r.URL.Path)
			w.WriteHeader(http.StatusUnauthorized) // an answer of any kind counts as reachable
		}))
		defer up.Close()
		o := providerOptions(t, []provider{{Alias: "up", Kind: "llm", BaseURL: up.URL + "/v1"}})
		o.Network = true
		c := wantCheck(t, []Check{newEnv(o).providerCheck(context.Background(), &fakeDB{}, nil)}, "providers", StatusOK)
		if !strings.Contains(c.Detail, "every base URL answered") {
			t.Fatalf("detail = %q", c.Detail)
		}
		for _, p := range got {
			if strings.Contains(p, "key=") || strings.Contains(p, "token") {
				t.Fatalf("probe leaked credentials in the request path: %q", p)
			}
		}
	})

	t.Run("network probe unreachable", func(t *testing.T) {
		down := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
		addr := down.URL
		down.Close()
		o := providerOptions(t, []provider{{Alias: "down", Kind: "stt", BaseURL: addr + "/v1"}})
		o.Network = true
		c := wantCheck(t, []Check{newEnv(o).providerCheck(context.Background(), &fakeDB{}, nil)}, "providers", StatusWarn)
		if !strings.Contains(c.Detail, "down (") {
			t.Fatalf("detail should name the failing alias: %q", c.Detail)
		}
		if strings.Contains(c.Remedy, "firewall was measured") {
			t.Fatalf("doctor must not claim firewall knowledge: %q", c.Remedy)
		}
	})

	t.Run("provider without base url", func(t *testing.T) {
		o := providerOptions(t, []provider{{Alias: "hosted", Kind: "llm", BaseURL: ""}})
		o.Network = true
		wantCheck(t, []Check{newEnv(o).providerCheck(context.Background(), &fakeDB{}, nil)}, "providers", StatusWarn)
	})
}
