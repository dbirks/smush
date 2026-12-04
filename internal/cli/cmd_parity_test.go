package cli

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParityRequests(t *testing.T) {
	cases := []struct {
		args                      []string
		method, path, query, body string
	}{
		{[]string{"devices", "capabilities", "device-1"}, "GET", "/api/v1/devices/device-1/capabilities", "", ""},
		{[]string{"devices", "list"}, "GET", "/api/v1/devices", "", ""},
		{[]string{"devices", "revoke", "device-1", "--confirm"}, "POST", "/api/v1/devices/device-1/revoke", "", `"confirm":true`},
		{[]string{"apps", "inspect", "app-1"}, "GET", "/api/v1/apps/app-1", "", ""},
		{[]string{"pair", "fake-phrase"}, "POST", "/api/v1/admin/enrollments/approve-phrase", "", `"phrase":"fake-phrase"`},
		{[]string{"config", "get", "app-1", "--device", "device-1"}, "GET", "/api/v1/apps/app-1/config", "deviceId=device-1", ""},
		{[]string{"deploy", "app-1", "--generation", "3", "--device", "device-1"}, "POST", "/api/v1/apps/app-1/deployments", "", `"generation":3`},
		{[]string{"deploy", "status", "app-1", "--device", "device-1"}, "GET", "/api/v1/apps/app-1/deployments", "deviceId=device-1", ""},
	}
	for _, tc := range cases {
		t.Run(strings.Join(tc.args, "_"), func(t *testing.T) {
			called := false
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				called = true
				if r.Method != tc.method || r.URL.Path != tc.path || r.URL.RawQuery != tc.query {
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.String())
				}
				var b bytes.Buffer
				_, _ = b.ReadFrom(r.Body)
				if !strings.Contains(b.String(), tc.body) {
					t.Errorf("body %s", b.String())
				}
				fmt.Fprint(w, `{"id":"fake"}`)
			}))
			defer srv.Close()
			t.Setenv("SMUSH_SERVER", srv.URL)
			t.Setenv("SMUSH_TOKEN", "fake-token")
			var out bytes.Buffer
			app := &App{Out: &out, Err: &out, input: strings.NewReader("")}
			root := newRoot(app)
			root.SetArgs(append(tc.args, "--json"))
			if err := root.Execute(); err != nil {
				t.Fatal(err)
			}
			if !called || !strings.Contains(out.String(), `"schema":"smush.cli/v1"`) {
				t.Fatal(out.String())
			}
		})
	}
}
func TestLoginRemembersServer(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{}`) }))
	defer srv.Close()
	t.Setenv("SMUSH_SERVER", "")
	t.Setenv("SMUSH_TOKEN", "")
	home := t.TempDir()
	var out bytes.Buffer
	app := &App{Out: &out, Err: &out, input: strings.NewReader("fake-token\n")}
	root := newRoot(app)
	root.SetArgs([]string{"login", "--home", home, "--server", srv.URL, "--token-stdin"})
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(home, "config", "server-url"))
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("server permissions: %v %v", info, err)
	}
	app = &App{Out: &out, Err: &out, input: strings.NewReader("")}
	root = newRoot(app)
	root.SetArgs([]string{"devices", "list", "--home", home})
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	if app.Server != srv.URL {
		t.Fatalf("server %q", app.Server)
	}
}

func TestDeployRegistersMissingApp(t *testing.T) {
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		if len(calls) == 1 {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"error":{"code":"NOT_FOUND","message":"unknown app"}}`)
			return
		}
		if len(calls) == 2 {
			fmt.Fprint(w, `{"id":"fake-uuid"}`)
			return
		}
		fmt.Fprint(w, `{"generation":1}`)
	}))
	defer srv.Close()
	t.Setenv("SMUSH_SERVER", srv.URL)
	t.Setenv("SMUSH_TOKEN", "fake-token")
	var out bytes.Buffer
	app := &App{Out: &out, Err: &out, input: strings.NewReader("")}
	root := newRoot(app)
	root.SetArgs([]string{"deploy", "../build/testdata/hello-script", "--json"})
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	want := []string{"POST /api/v1/apps/com.example.hello/generations", "POST /api/v1/apps", "POST /api/v1/apps/com.example.hello/generations"}
	if strings.Join(calls, "|") != strings.Join(want, "|") {
		t.Fatalf("requests: %v", calls)
	}
}

func TestDoctorFlags(t *testing.T) {
	var out bytes.Buffer
	app := &App{Out: &out, Err: &out, input: strings.NewReader("")}
	root := newRoot(app)
	root.SetArgs([]string{"doctor", "--dev", "--deep", "--json", "--home", t.TempDir()})
	// A doctor run against an empty home reports a failed health check, which since M1-R-012 is a
	// command failure (exit 7) carrying the report, not a usage error: the flag parsing this test
	// pins must not change that.
	if code := app.run(root); code == 2 {
		t.Fatalf("doctor was classified as a usage error (exit 2): %s", out.String())
	}
	if !strings.Contains(out.String(), `"ci-prereqs"`) {
		t.Fatalf("dev check missing: %s", out.String())
	}
	doctorCmd, _, err := root.Find([]string{"doctor"})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"dev", "deep"} {
		value, err := doctorCmd.Flags().GetBool(name)
		if err != nil || !value {
			t.Fatalf("%s flag = %v, %v", name, value, err)
		}
	}
}

func TestParityCommandHelp(t *testing.T) {
	root := newRoot(&App{Out: &bytes.Buffer{}, Err: &bytes.Buffer{}, input: strings.NewReader("")})
	for _, name := range []string{"deps", "pair"} {
		cmd, _, err := root.Find([]string{name})
		if err != nil || cmd.Short == "" || cmd.Example == "" {
			t.Fatalf("%s missing description or example", name)
		}
	}
}

func TestBuildWritesOutputs(t *testing.T) {
	for _, custom := range []bool{false, true} {
		t.Run(fmt.Sprint(custom), func(t *testing.T) {
			dir := t.TempDir()
			for _, name := range []string{"smush.toml", "src/main.ts", "src/util.ts"} {
				data, err := os.ReadFile(filepath.Join("../build/testdata/hello-script", name))
				if err != nil {
					t.Fatal(err)
				}
				dest := filepath.Join(dir, name)
				if err := os.MkdirAll(filepath.Dir(dest), 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(dest, data, 0644); err != nil {
					t.Fatal(err)
				}
			}
			output := filepath.Join(dir, ".smush/build/bundle.js")
			args := []string{"build", "--project", dir, "--json"}
			if custom {
				output = filepath.Join(dir, "other", "custom.js")
				args = append(args, "--output", output)
			}
			var out bytes.Buffer
			app := &App{Out: &out, Err: &out, input: strings.NewReader("")}
			root := newRoot(app)
			root.SetArgs(args)
			if err := root.Execute(); err != nil {
				t.Fatal(err)
			}
			for _, path := range []string{output, filepath.Join(filepath.Dir(output), "manifest.json")} {
				data, err := os.ReadFile(path)
				if err != nil || len(data) == 0 {
					t.Fatalf("%s: %v", path, err)
				}
				if !strings.Contains(out.String(), path) {
					t.Fatalf("output missing %s: %s", path, out.String())
				}
			}
		})
	}
}
