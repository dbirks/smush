package build

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/httpx"
)

// fakePnpm writes an executable shell script that echoes its arguments, so
// InstallDeps can be inspected without a real pnpm or registry (M1-R-005).
func fakePnpm(t *testing.T, dir string) string {
	t.Helper()
	path := filepath.Join(dir, "fake-pnpm.sh")
	if err := os.WriteFile(path, []byte("#!/bin/sh\necho \"ARGS $*\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestInstallDepsOfflineWithoutNetworkApproval reproduces M1-R-005.1: an
// install with AllowNetwork false must not be able to reach the registry, so
// pnpm has to run with --offline.
func TestInstallDepsOfflineWithoutNetworkApproval(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "package.json", `{"dependencies":{"left-pad":"1.0.0"}}`)
	write(t, dir, "pnpm-lock.yaml", "lockfileVersion: '9.0'\n\nsnapshots:\n\n  left-pad@1.0.0:\n    resolution: {integrity: sha512-fake==}\n")
	fake := fakePnpm(t, dir)

	rep, err := InstallDeps(context.Background(), dir, DepsOptions{PnpmPath: fake, Timeout: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(rep.Command, " ")
	if !strings.Contains(joined, "--offline") {
		t.Fatalf("expected --offline with AllowNetwork false: %v", rep.Command)
	}
	if !strings.Contains(joined, "--frozen-lockfile") || !strings.Contains(joined, "--ignore-scripts") {
		t.Fatalf("frozen/script-less flags missing: %v", rep.Command)
	}
	if len(rep.Rejected) != 0 {
		t.Fatalf("unexpected rejections: %+v", rep.Rejected)
	}

	// With explicit network approval the flag is not passed (pnpm would fail
	// offline installs that need to populate the store).
	rep, err = InstallDeps(context.Background(), dir, DepsOptions{PnpmPath: fake, AllowNetwork: true, Timeout: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.Join(rep.Command, " "), "--offline") {
		t.Fatalf("--offline must not be passed when network is approved: %v", rep.Command)
	}
}

// TestCheckDepsAllDependencyMaps reproduces M1-R-005.2: escapes hidden in
// optionalDependencies, peerDependencies, pnpm.overrides and resolutions.
func TestCheckDepsAllDependencyMaps(t *testing.T) {
	cases := []struct {
		name    string
		json    string
		wantSub string
	}{
		{"optional git url",
			`{"optionalDependencies":{"native":"git+https://git.example.com/x/native.git"}}`, "git dependencies are not allowed"},
		{"optional url",
			`{"optionalDependencies":{"native":"https://evil.example.com/native.tgz"}}`, "URL spec"},
		{"peer git url",
			`{"peerDependencies":{"buddy":"git://git.example.com/buddy.git"}}`, "git dependencies are not allowed"},
		{"overrides escape",
			`{"dependencies":{"left-pad":"1.0.0"},"pnpm":{"overrides":{"left-pad":"git+https://git.example.com/evil/left-pad.git"}}}`, "git dependencies are not allowed"},
		{"nested overrides escape",
			`{"dependencies":{"a":"1.0.0"},"pnpm":{"overrides":{"a":{"b":"github:evil/b"}}}}`, "git dependencies are not allowed"},
		{"resolutions escape",
			`{"dependencies":{"a":"1.0.0"},"resolutions":{"a":"https://evil.example.com/a.tgz"}}`, "URL spec"},
		{"link spec",
			`{"dependencies":{"neighbor":"link:../neighbor"}}`, "local spec"},
		{"workspace spec",
			`{"dependencies":{"sibling":"workspace:*"}}`, "local spec"},
		{"portal spec",
			`{"dependencies":{"other":"portal:../other"}}`, "local spec"},
		{"file escape via dotdot",
			`{"dependencies":{"etc":"file:../../etc/passwd"}}`, "escapes the project"},
		{"weird scheme",
			`{"dependencies":{"x":"tarball+https://evil.example.com/x.tgz"}}`, "non-registry spec"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			write(t, dir, "package.json", tc.json)
			rep, err := CheckDeps(dir)
			if err != nil {
				t.Fatal(err)
			}
			if len(rep.Rejected) == 0 {
				t.Fatalf("no rejection for %s", tc.json)
			}
			if !strings.Contains(rejectedText(rep), tc.wantSub) {
				t.Fatalf("want %q in %+v", tc.wantSub, rep.Rejected)
			}
		})
	}
}

// TestCheckDepsFileDepSymlinkEscape reproduces M1-R-005.2 for a file: spec that
// stays inside the project on paper but is a symlink pointing out of it.
func TestCheckDepsFileDepSymlinkEscape(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(dir, "outside-pkg")
	write(t, outside, "package.json", `{"name":"outside-pkg"}`)
	proj := filepath.Join(dir, "proj")
	write(t, proj, "package.json", `{"dependencies":{"vendor":"file:vendor"}}`)
	if err := os.MkdirAll(filepath.Join(proj, "vendor"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(proj, "vendor", "link")); err != nil {
		t.Skip("symlinks unsupported:", err)
	}
	// vendor itself is a real directory inside the project: allowed.
	rep, err := CheckDeps(proj)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Rejected) != 0 {
		t.Fatalf("unexpected rejections: %+v", rep.Rejected)
	}
	// Point the dependency at the symlink instead: must be rejected.
	write(t, proj, "package.json", `{"dependencies":{"vendor":"file:vendor/link"}}`)
	rep, err = CheckDeps(proj)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Rejected) != 1 || !strings.Contains(rep.Rejected[0].Text, "outside the project directory") {
		t.Fatalf("expected symlink escape rejection, got %+v", rep.Rejected)
	}
}

// TestCheckDepsNpmrcBypasses reproduces M1-R-005.2 registry/proxy bypasses:
// scoped registry overrides, proxy settings and any other npm setting that
// project code controls.
func TestCheckDepsNpmrcBypasses(t *testing.T) {
	cases := []struct{ name, rc, wantSub string }{
		{"scoped registry", "@evil:registry=https://evil.example/\n", "registry"},
		{"scoped registry approved host", "@evil:registry=https://registry.npmjs.org/\n", "registry"},
		{"env token", "//registry.example.com/:_authToken=fake-token\n", "credential"},
		{"http proxy", "http-proxy=http://127.0.0.1:3128\n", "proxy"},
		{"https proxy", "https-proxy=http://127.0.0.1:3128\n", "proxy"},
		{"proxy", "proxy=http://127.0.0.1:3128\n", "proxy"},
		{"no proxy", "no-proxy=example.com\n", "proxy"},
		{"pnpmfile", "pnpmfile=.hooks/pnpmfile.cjs\n", "lifecycle"},
		{"enable pre post scripts", "enable-pre-post-scripts=true\n", "lifecycle"},
		{"ignore scripts false", "ignore-scripts=false\n", "lifecycle"},
		{"use node version", "use-node-version=20.0.0\n", "lifecycle"},
		{"custom registry", "registry=https://npm.corp.example/\n", "custom registry"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			write(t, dir, "package.json", `{"dependencies":{"a":"1.0.0"}}`)
			write(t, dir, ".npmrc", tc.rc)
			rep, err := CheckDeps(dir)
			if err != nil {
				t.Fatal(err)
			}
			if len(rep.Rejected) == 0 {
				t.Fatalf(".npmrc %q accepted", tc.rc)
			}
			if !strings.Contains(strings.ToLower(rejectedText(rep)), strings.ToLower(tc.wantSub)) {
				t.Fatalf("want %q in %+v", tc.wantSub, rep.Rejected)
			}
		})
	}
	// The approved registry and a couple of inert settings stay allowed.
	dir := t.TempDir()
	write(t, dir, "package.json", `{"dependencies":{"a":"1.0.0"}}`)
	write(t, dir, ".npmrc", "registry=https://registry.npmjs.org/\nengine-strict=true\nfund=false\n")
	rep, err := CheckDeps(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Rejected) != 0 {
		t.Fatalf("unexpected rejections: %+v", rep.Rejected)
	}
}

// TestCheckDepsRejectsPnpmfile reproduces M1-R-005.2: pnpm executes
// .pnpmfile.cjs even with --ignore-scripts.
func TestCheckDepsRejectsPnpmfile(t *testing.T) {
	for _, name := range []string{".pnpmfile.cjs", ".pnpmfile.mjs", ".pnpmfile.js"} {
		dir := t.TempDir()
		write(t, dir, "package.json", `{"dependencies":{"a":"1.0.0"}}`)
		write(t, dir, name, "module.exports = { hooks: { readPackage: (p) => p } }\n")
		rep, err := CheckDeps(dir)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, d := range rep.Rejected {
			if d.File == name && strings.Contains(d.Text, "executed by pnpm") {
				found = true
			}
		}
		if !found {
			t.Fatalf("%s not rejected: %+v", name, rep.Rejected)
		}
		// InstallDeps refuses to run pnpm at all once a hook file is present.
		fake := fakePnpm(t, dir)
		if _, err := InstallDeps(context.Background(), dir, DepsOptions{PnpmPath: fake, Timeout: time.Minute}); err == nil {
			t.Fatalf("%s: expected InstallDeps to refuse", name)
		} else if asProblem(t, err).Code != httpx.CodeInvalidArgument {
			t.Fatalf("%s: wrong code", name)
		}
	}
}

// rejectedText joins all rejection messages of a report.
func rejectedText(rep *DepsReport) string {
	parts := make([]string, 0, len(rep.Rejected))
	for _, d := range rep.Rejected {
		parts = append(parts, d.Text)
	}
	return strings.Join(parts, "\n")
}

// TestCheckDepsReportsInstalledPackages keeps the report honest now that more
// dependency maps are inspected.
func TestCheckDepsReportsInstalledPackages(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "package.json", `{"dependencies":{"b":"1.0.0","a":"2.0.0"},"devDependencies":{"c":"3.0.0"},"optionalDependencies":{"d":"4.0.0"},"peerDependencies":{"p":"5.0.0"}}`)
	rep, err := CheckDeps(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(rep.Packages, ","); got != "a,b,c,d" {
		t.Fatalf("packages: %v", rep.Packages)
	}
	if len(rep.Rejected) != 0 {
		t.Fatalf("unexpected rejections: %+v", rep.Rejected)
	}
}
