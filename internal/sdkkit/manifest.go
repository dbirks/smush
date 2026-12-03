// Package sdkkit implements the local Smush SDK kit lifecycle: packing
// @smush/* tarballs from a source checkout, verifying and installing a kit into
// a standalone app project's vendor/smush-sdk/, and describing the embedded
// capability catalog (PKG-02, PKG-03, SDK-06).
package sdkkit

import (
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/dbirks/smush/internal/httpx"
)

// KitManifest is the machine-readable manifest stored in kit.json.
type KitManifest struct {
	KitVersion          string         `json:"kitVersion"`
	Packages            []PackageEntry `json:"packages"`
	CapabilitiesCatalog string         `json:"capabilitiesCatalog"`
	ReactVersion        string         `json:"reactVersion"`
}

// PackageEntry describes one packed @smush/* tarball inside a kit.
type PackageEntry struct {
	Name      string          `json:"name"`
	Version   string          `json:"version"`
	File      string          `json:"file"`
	Integrity string          `json:"integrity"`
	License   string          `json:"license"`
	Exports   json.RawMessage `json:"exports"`
}

// LoadManifest reads and parses <kitDir>/kit.json.
func LoadManifest(kitDir string) (*KitManifest, []byte, error) {
	path := filepath.Join(kitDir, "kit.json")
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil, httpx.Errorf(httpx.CodeNotFound, "SDK kit manifest not found at %s", path)
		}
		return nil, nil, httpx.Errorf(httpx.CodeInternal, "read %s: %v", path, err)
	}
	var m KitManifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, nil, httpx.Errorf(httpx.CodeInvalidArgument, "parse %s: %v", path, err)
	}
	if m.KitVersion == "" {
		return nil, nil, httpx.Errorf(httpx.CodeInvalidArgument, "%s: missing kitVersion", path)
	}
	if len(m.Packages) == 0 {
		return nil, nil, httpx.Errorf(httpx.CodeInvalidArgument, "%s: kit contains no packages", path)
	}
	return &m, data, nil
}

// VerifyKit loads kit.json and verifies the SHA-512 SRI integrity hash of
// every tarball referenced by the manifest before anything is copied.
func VerifyKit(kitDir string) (*KitManifest, []byte, error) {
	m, raw, err := LoadManifest(kitDir)
	if err != nil {
		return nil, nil, err
	}
	for _, pkg := range m.Packages {
		if !isSafeTarballName(pkg.File) {
			return nil, nil, httpx.Errorf(httpx.CodeInvalidArgument, "invalid tarball filename %q in kit.json", pkg.File)
		}
		if !strings.HasPrefix(pkg.Integrity, "sha512-") {
			return nil, nil, httpx.Errorf(httpx.CodeInvalidArgument, "package %s (%s) is missing sha512 integrity", pkg.Name, pkg.File)
		}
		tgzPath := filepath.Join(kitDir, pkg.File)
		data, err := os.ReadFile(tgzPath)
		if err != nil {
			if os.IsNotExist(err) {
				return nil, nil, httpx.Errorf(httpx.CodeNotFound, "SDK kit tarball missing: %s", tgzPath)
			}
			return nil, nil, httpx.Errorf(httpx.CodeInternal, "read tarball %s: %v", tgzPath, err)
		}
		actual := computeSRI(data)
		if actual != pkg.Integrity {
			return nil, nil, httpx.Errorf(httpx.CodeInvalidArgument,
				"integrity mismatch for %s (%s): expected %s, got %s", pkg.Name, pkg.File, pkg.Integrity, actual)
		}
	}
	return m, raw, nil
}

func computeSRI(data []byte) string {
	sum := sha512.Sum512(data)
	return "sha512-" + base64.StdEncoding.EncodeToString(sum[:])
}

func isSafeTarballName(name string) bool {
	if name == "" || name == "." || name == ".." || !strings.HasSuffix(name, ".tgz") {
		return false
	}
	return !strings.ContainsAny(name, `/\`) && filepath.Base(name) == name
}

// CompareSemver compares two semver strings (major.minor.patch[-pre]).
// Returns -1 if a < b, 0 if a == b, 1 if a > b.
func CompareSemver(a, b string) (int, error) {
	pa, err := parseSemver(a)
	if err != nil {
		return 0, fmt.Errorf("invalid version %q: %w", a, err)
	}
	pb, err := parseSemver(b)
	if err != nil {
		return 0, fmt.Errorf("invalid version %q: %w", b, err)
	}
	for i := 0; i < 3; i++ {
		if pa.nums[i] < pb.nums[i] {
			return -1, nil
		}
		if pa.nums[i] > pb.nums[i] {
			return 1, nil
		}
	}
	// Release > prerelease.
	if pa.pre == "" && pb.pre != "" {
		return 1, nil
	}
	if pa.pre != "" && pb.pre == "" {
		return -1, nil
	}
	if pa.pre < pb.pre {
		return -1, nil
	}
	if pa.pre > pb.pre {
		return 1, nil
	}
	return 0, nil
}

type semver struct {
	nums [3]int
	pre  string
}

func parseSemver(s string) (semver, error) {
	s = strings.TrimSpace(strings.TrimPrefix(s, "v"))
	if i := strings.IndexByte(s, '+'); i >= 0 {
		s = s[:i]
	}
	var pre string
	if i := strings.IndexByte(s, '-'); i >= 0 {
		pre = s[i+1:]
		s = s[:i]
	}
	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return semver{}, fmt.Errorf("expected major.minor.patch")
	}
	var out semver
	out.pre = pre
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil || n < 0 {
			return semver{}, fmt.Errorf("invalid numeric part %q", p)
		}
		out.nums[i] = n
	}
	return out, nil
}
