package doctor

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func engineOptions(t *testing.T, content string, mutate func(Options, *memFS)) Options {
	t.Helper()
	o, m, home := baseOptions()
	o.RepoRoot = home
	o.EngineVersionFile = inHome(home, "engines", "quickjs", "VERSION")
	if content != "" {
		m.addFile(o.EngineVersionFile, content, 0o644)
	}
	if mutate != nil {
		mutate(o, m)
	}
	return o
}

const pinnedVersion = `name=quickjs-ng
tag=v0.18.0
url=https://github.com/quickjs-ng/quickjs/releases/download/v0.18.0/quickjs-amalgam.zip
sha256=6c05066a6b62b483e2ba0f83d7a16688c6958182b214bfd693529434cef84a9e
license=MIT
`

func TestEngineCheck(t *testing.T) {
	t.Run("pinned", func(t *testing.T) {
		o := engineOptions(t, pinnedVersion, nil)
		c := wantCheck(t, []Check{newEnv(o).engineCheck()}, "engine", StatusOK)
		for _, want := range []string{"quickjs-ng", "v0.18.0", "6c05066a6b62", "MIT"} {
			if !strings.Contains(c.Detail, want) {
				t.Fatalf("detail lost %q: %q", want, c.Detail)
			}
		}
	})

	t.Run("pin file absent", func(t *testing.T) {
		o := engineOptions(t, "", nil)
		c := wantCheck(t, []Check{newEnv(o).engineCheck()}, "engine", StatusSkip)
		if !strings.Contains(c.Remedy, "fetch-quickjs") {
			t.Fatalf("remedy should point at the fetch script: %q", c.Remedy)
		}
	})

	t.Run("pin file unreadable", func(t *testing.T) {
		o := engineOptions(t, pinnedVersion, func(op Options, m *memFS) {
			m.statErr(op.EngineVersionFile, errors.New("permission denied"))
			m.set(op.EngineVersionFile, func(v *memFile) { v.err = errors.New("permission denied") })
		})
		wantCheck(t, []Check{newEnv(o).engineCheck()}, "engine", StatusFail)
	})

	for _, tc := range []struct {
		name string
		body string
	}{
		{"no tag", "name=quickjs-ng\nsha256=" + strings.Repeat("a", 64) + "\nlicense=MIT\n"},
		{"short sha", "name=quickjs-ng\ntag=v0.18.0\nsha256=abc123\nlicense=MIT\n"},
		{"no license", "name=quickjs-ng\ntag=v0.18.0\nsha256=" + strings.Repeat("a", 64) + "\n"},
		{"http url", "name=quickjs-ng\ntag=v0.18.0\nsha256=" + strings.Repeat("a", 64) + "\nlicense=MIT\nurl=http://example.invalid/x.zip\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := engineOptions(t, tc.body, nil)
			c := wantCheck(t, []Check{newEnv(o).engineCheck()}, "engine", StatusFail)
			if strings.Contains(c.Detail, "license=MIT") {
				t.Fatalf("detail should not echo raw file text: %q", c.Detail)
			}
		})
	}

	t.Run("fetched sources match", func(t *testing.T) {
		o := engineOptions(t, pinnedVersion, func(op Options, m *memFS) {
			m.addFile(engineSrc(op.EngineVersionFile, ".sha256"),
				"6c05066a6b62b483e2ba0f83d7a16688c6958182b214bfd693529434cef84a9e\n", 0o644)
		})
		c := wantCheck(t, []Check{newEnv(o).engineCheck()}, "engine", StatusOK)
		if !strings.Contains(c.Detail, "fetched sources match") {
			t.Fatalf("detail = %q", c.Detail)
		}
	})

	t.Run("fetched sources differ", func(t *testing.T) {
		o := engineOptions(t, pinnedVersion, func(op Options, m *memFS) {
			m.addFile(engineSrc(op.EngineVersionFile, ".sha256"), strings.Repeat("b", 64), 0o644)
		})
		c := wantCheck(t, []Check{newEnv(o).engineCheck()}, "engine", StatusWarn)
		if !strings.Contains(c.Remedy, "fetch-quickjs.sh") {
			t.Fatalf("remedy = %q", c.Remedy)
		}
	})

	t.Run("embedded engine probe reports warn", func(t *testing.T) {
		o := engineOptions(t, pinnedVersion, nil)
		o.EngineProbe = func() (string, string) { return StatusWarn, "embedded engine is a debug build" }
		wantCheck(t, []Check{newEnv(o).engineCheck()}, "engine", StatusWarn)
	})

	t.Run("no repository root", func(t *testing.T) {
		o, m, _ := baseOptions()
		m.wd = ""
		o.RepoRoot = ""
		c := wantCheck(t, []Check{newEnv(o).engineCheck()}, "engine", StatusSkip)
		if c.Remedy == "" {
			t.Fatal("skip needs a remedy")
		}
	})
}

func TestOCICheck(t *testing.T) {
	tests := []struct {
		name     string
		probe    func(context.Context) error
		missing  []string // tools LookPath must not find
		docker   bool
		want     string
		contains string
	}{
		{name: "rootless podman works", want: StatusOK, contains: "rootless podman available"},
		{
			name: "podman absent",
			probe: func(context.Context) error {
				return errors.New("podman not found; OCI backends are optional — install rootless podman")
			},
			want:     StatusSkip,
			contains: "podman not found",
		},
		{
			name:     "docker present but useless here",
			probe:    func(context.Context) error { return errors.New("podman not found") },
			docker:   true,
			want:     StatusSkip,
			contains: "docker is present but the OCI driver only speaks rootless podman",
		},
		{
			name: "rootful podman",
			probe: func(context.Context) error {
				return errors.New("rootless podman is required; rootful or invalid podman info")
			},
			want:     StatusWarn,
			contains: "rootless podman is required",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			o, _, _ := baseOptions()
			o.OCIAvailable = tc.probe
			if tc.probe == nil {
				o.OCIAvailable = func(context.Context) error { return nil }
			}
			o.LookPath = func(name string) (string, error) {
				if name == "podman" {
					if strings.Contains(tc.name, "works") {
						return "/usr/bin/podman", nil
					}
					return "", errors.New("not found")
				}
				if name == "docker" && tc.docker {
					return "/usr/bin/docker", nil
				}
				return "", errors.New("not found")
			}
			c := wantCheck(t, []Check{newEnv(o).ociCheck(context.Background())}, "oci", tc.want)
			if !strings.Contains(c.Detail, tc.contains) {
				t.Fatalf("detail = %q, want %q", c.Detail, tc.contains)
			}
			if c.Status == StatusFail {
				t.Fatal("the optional OCI runtime must never fail the base server")
			}
		})
	}
}

func TestAssetsCheck(t *testing.T) {
	o, _, _ := baseOptions()
	o.Assets = func() bool { return true }
	wantCheck(t, []Check{assetsCheck(o)}, "assets", StatusOK)

	o.Assets = func() bool { return false }
	c := wantCheck(t, []Check{assetsCheck(o)}, "assets", StatusFail)
	if !strings.Contains(c.Remedy, "make web") {
		t.Fatalf("remedy = %q", c.Remedy)
	}

	// The production default reaches internal/web instead of reporting "unavailable".
	o.Assets = nil
	if got := assetsCheck(o); got.Status == StatusSkip {
		t.Fatalf("assets check must have a default probe, got %+v", got)
	}
}

func TestParseEngineVersion(t *testing.T) {
	inf, problems := parseEngineVersion(pinnedVersion)
	if len(problems) != 0 {
		t.Fatalf("problems = %v", problems)
	}
	if inf.Name != "quickjs-ng" || inf.Tag != "v0.18.0" || inf.License != "MIT" {
		t.Fatalf("parsed = %+v", inf)
	}
	if _, problems := parseEngineVersion("garbage\n"); len(problems) == 0 {
		t.Fatal("garbage must not parse")
	}
}

// engineSrc names a sibling of the VERSION pin file, in the directory scripts/fetch-quickjs.sh uses.
func engineSrc(versionFile, name string) string {
	dir := versionFile[:strings.LastIndex(versionFile, "/")]
	return dir + "/src/" + name
}
