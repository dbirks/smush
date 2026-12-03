package build

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha512"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBundleRejectsTamperedRuntimeKit(t *testing.T) {
	proj := npmProject(t, t.TempDir(), `import {value} from "@smush/runtime"; export default value;`)
	installPkg(t, proj, "@smush/runtime", "@smush/runtime", "1.0.0", "export const value = 1;")
	kit := filepath.Join(proj, "vendor/smush-sdk")
	if err := os.MkdirAll(kit, 0755); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(kit, "runtime.tgz")
	f, err := os.Create(archive)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	for _, name := range []string{"package.json", "index.js"} {
		data, err := os.ReadFile(filepath.Join(proj, "node_modules/@smush/runtime", name))
		if err != nil {
			t.Fatal(err)
		}
		if err := tw.WriteHeader(&tar.Header{Name: "package/" + name, Mode: 0644, Size: int64(len(data))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha512.Sum512(data)
	write(t, proj, "vendor/smush-sdk/kit.json", fmt.Sprintf(`{"kitVersion":"1","packages":[{"name":"@smush/runtime","version":"1.0.0","file":"runtime.tgz","integrity":"sha512-%s"}]}`, base64.StdEncoding.EncodeToString(sum[:])))
	write(t, proj, "pnpm-lock.yaml", "lockfileVersion: '9.0'\npackages:\n  '@smush/runtime@file:vendor/smush-sdk/runtime.tgz': {}\nsnapshots:\n  '@smush/runtime@file:vendor/smush-sdk/runtime.tgz': {}\n")
	bundleOK(t, proj, Options{Target: "preview"})
	t.Setenv("SMUSH_BUILD_SKIP_FROZEN_INSTALL", "")
	write(t, proj, "node_modules/@smush/runtime/index.js", "export const value = 2;")
	p := bundleFails(t, proj)
	if !strings.Contains(p.Message, "contents differ") {
		t.Fatal(p.Message)
	}
}
