package sdkkit_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/dbirks/smush/internal/sdkkit"
)

// AC-25/AC-20 publication guard: an SDK kit is packed straight out of the
// repo's @smush/* package sources, so a stray `.npmrc`, netrc file or npm
// auth line inside a package tree could ship the developer's registry
// credentials to every machine that installs the kit. These tests pin that
// nothing auth-shaped exists in any directory the kit is packed from, and that
// the scanner actually detects such content when planted (fake tokens only).

// kitPackageNames reads KIT_PACKAGE_NAMES from the packing tool itself, so the
// guard always covers exactly what `pnpm sdk:pack` puts into a kit.
func kitPackageNames(t *testing.T, repoRoot string) []string {
	t.Helper()
	src, err := os.ReadFile(filepath.Join(repoRoot, "tooling", "src", "pack.ts"))
	if err != nil {
		t.Fatalf("read tooling/src/pack.ts: %v", err)
	}
	m := regexp.MustCompile(`KIT_PACKAGE_NAMES\s*=\s*\[([\s\S]*?)\]`).FindSubmatch(src)
	if m == nil {
		t.Fatal("KIT_PACKAGE_NAMES not found in tooling/src/pack.ts")
	}
	var names []string
	for _, q := range regexp.MustCompile(`"([^"]+)"`).FindAllStringSubmatch(string(m[1]), -1) {
		names = append(names, q[1])
	}
	if len(names) < 5 {
		t.Fatalf("unexpected KIT_PACKAGE_NAMES list: %v", names)
	}
	return names
}

var (
	// npmrc/netrc auth settings: `_auth=`, `_authToken: //…/:_authToken=`, `_password=`.
	authSettingRe = regexp.MustCompile(`(?im)^[ \t]*(_auth(oken|or|ization)?|_password|//[^ \t/]+/:_auth(oken|or)?)[ \t]*[=:]`)
	// An npm token value (npm_ + 36 chars) or an NPM_TOKEN assignment.
	npmTokenValueRe = regexp.MustCompile(`\bnpm_[0-9A-Za-z]{36}\b`)
	npmTokenEnvRe   = regexp.MustCompile(`(?m)(^|[^A-Za-z0-9_])NPM_TOKEN[ \t]*[=:]`)
	authFileNames   = map[string]bool{".npmrc": true, ".netrc": true, "_netrc": true}
)

// findPublicationAuth reports auth-shaped content in one packed file body.
func findPublicationAuth(name string, data []byte) []string {
	var findings []string
	base := filepath.Base(name)
	if authFileNames[base] || strings.EqualFold(base, "npmrc") {
		findings = append(findings, name+": file named "+base)
	}
	if bytes.IndexByte(data, 0) >= 0 {
		return findings // binary payload: no textual auth lines to pack
	}
	text := string(data)
	for _, line := range strings.Split(text, "\n") {
		if authSettingRe.MatchString(line) {
			findings = append(findings, name+": auth setting line "+strings.TrimSpace(line))
		}
		if npmTokenValueRe.MatchString(line) {
			findings = append(findings, name+": npm token value")
		}
		if npmTokenEnvRe.MatchString(line) {
			findings = append(findings, name+": NPM_TOKEN assignment")
		}
	}
	return findings
}

// scanTree checks every file under root (skipping node_modules, which npm pack
// never includes and `smush sdk install` never reads from the source tree).
func scanTree(t *testing.T, root string) []string {
	t.Helper()
	var findings []string
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "node_modules" {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		findings = append(findings, findPublicationAuth(filepath.ToSlash(rel), data)...)
		return nil
	})
	if err != nil {
		t.Fatalf("scan %s: %v", root, err)
	}
	return findings
}

func makeKitTarball(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var raw bytes.Buffer
	tw := tar.NewWriter(&raw)
	for name, body := range files {
		hdr := &tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Format: tar.FormatPAX}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	if _, err := zw.Write(raw.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return gz.Bytes()
}

// scanKitDir checks every loose file of an unpacked kit plus the entries of
// every .tgz in it (kit.json, catalog.json, docs/ and the tarballs alike).
func scanKitDir(t *testing.T, kitDir string) []string {
	t.Helper()
	var findings []string
	err := filepath.WalkDir(kitDir, func(path string, d os.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(kitDir, path)
		if strings.HasSuffix(rel, ".tgz") {
			findings = append(findings, scanTarballEntries(rel, data)...)
			return nil
		}
		findings = append(findings, findPublicationAuth(filepath.ToSlash(rel), data)...)
		return nil
	})
	if err != nil {
		t.Fatalf("scan kit %s: %v", kitDir, err)
	}
	return findings
}

func scanTarballEntries(name string, tgz []byte) []string {
	var findings []string
	zr, err := gzip.NewReader(bytes.NewReader(tgz))
	if err != nil {
		// Not a gzip stream: scan it as a plain file.
		return findPublicationAuth(name, tgz)
	}
	defer zr.Close()
	tr := tar.NewReader(zr)
	for {
		hdr, err := tr.Next()
		if err != nil {
			break
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		var body bytes.Buffer
		if _, err := body.ReadFrom(tr); err != nil {
			continue
		}
		entry := name + "!" + filepath.ToSlash(hdr.Name)
		findings = append(findings, findPublicationAuth(entry, body.Bytes())...)
	}
	return findings
}

func makeKitWithTarballs(t *testing.T, dir string, tarballs map[string][]byte) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	var entries []sdkkit.PackageEntry
	for file, data := range tarballs {
		name := "@smush/" + strings.TrimSuffix(strings.TrimPrefix(file, "smush-"), ".tgz")
		if err := os.WriteFile(filepath.Join(dir, file), data, 0o644); err != nil {
			t.Fatal(err)
		}
		entries = append(entries, sdkkit.PackageEntry{
			Name:      name,
			Version:   "0.1.0",
			File:      file,
			Integrity: sri512(data),
			License:   "Apache-2.0",
			Exports:   json.RawMessage(`{".":{"import":"./dist/index.js"}}`),
		})
	}
	raw, err := json.Marshal(sdkkit.KitManifest{
		KitVersion:          "0.1.0",
		Packages:            entries,
		CapabilitiesCatalog: "catalog.json",
		ReactVersion:        "19.3.1",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "kit.json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestKitSourceTreesCarryNoPublicationAuth(t *testing.T) {
	root, ok, err := sdkkit.FindRepoRoot("")
	if err != nil || !ok {
		t.Fatalf("locate repo root: ok=%v err=%v", ok, err)
	}
	names := kitPackageNames(t, root)
	scanned := 0
	for _, pkg := range names {
		dir := filepath.Join(root, "packages", pkg)
		if _, err := os.Stat(filepath.Join(dir, "package.json")); err != nil {
			t.Fatalf("kit package %s has no manifest to guard: %v", pkg, err)
		}
		findings := scanTree(t, dir)
		if len(findings) > 0 {
			t.Fatalf("kit package %s carries publication auth material:\n  %s", pkg, strings.Join(findings, "\n  "))
		}
		scanned++
	}
	if scanned != len(names) {
		t.Fatalf("scanned %d of %d kit packages", scanned, len(names))
	}
	// Guard sanity: the manifest of every kit package exists and the scan is
	// therefore not running on empty directories.
	if _, err := os.ReadFile(filepath.Join(root, "packages", names[0], "package.json")); err != nil {
		t.Fatal(err)
	}
}

func TestPublicationGuardRejectsKitCarryingNpmrc(t *testing.T) {
	clean := makeKitTarball(t, map[string]string{
		"package/package.json":  `{"name":"@smush/sdk","version":"0.1.0"}`,
		"package/dist/index.js": "export const ok = 1;\n",
	})
	cleanKit := makeKitWithTarballs(t, filepath.Join(t.TempDir(), "kit"), map[string][]byte{"smush-sdk-0.1.0.tgz": clean})
	if got := scanKitDir(t, cleanKit); len(got) != 0 {
		t.Fatalf("clean kit reported: %v", got)
	}
	if _, _, err := sdkkit.VerifyKit(cleanKit); err != nil {
		t.Fatalf("clean kit must verify: %v", err)
	}

	dirty := makeKitTarball(t, map[string]string{
		"package/package.json": `{"name":"@smush/sdk","version":"0.1.0"}`,
		"package/.npmrc":       "registry=https://registry.npmjs.org/\n//registry.npmjs.org/:_authToken=${NPM_TOKEN_FAKE}\n",
		"package/dist/leak.js": "const t = \"npm_0f1e2d3c4b5a69788796a5b4c3d2e1f0a9b8\"; // fake\nexport default t;\n",
		"package/README.md":    "NPM_TOKEN = fake-token-for-test\n",
	})
	dirtyKit := makeKitWithTarballs(t, filepath.Join(t.TempDir(), "kit"), map[string][]byte{"smush-sdk-0.1.0.tgz": dirty})
	got := scanKitDir(t, dirtyKit)
	want := []string{".npmrc", "npm token value", "NPM_TOKEN assignment"}
	for _, w := range want {
		found := false
		for _, f := range got {
			if strings.Contains(f, w) {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("guard missed %q; findings:\n  %s", w, strings.Join(got, "\n  "))
		}
	}
}
