package build

import (
	"os"
	"path/filepath"
	"testing"
)

func TestProjectStoreDirReadsModulesYaml(t *testing.T) {
	for name, tc := range map[string]struct{ body, want string }{
		"json style (pnpm 10+)": {"{\n  \"layoutVersion\": 5,\n  \"storeDir\": \"/home/runner/setup-pnpm/store/v11\",\n  \"virtualStoreDir\": \".pnpm\"\n}\n", "/home/runner/setup-pnpm/store"},
		"yaml style":            {"layoutVersion: 5\nstoreDir: /mnt/x/.pnpm-store/v3\n", "/mnt/x/.pnpm-store"},
		"relative is ignored":   {"storeDir: store/v3\n", ""},
		"missing key":           {"layoutVersion: 5\n", ""},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.MkdirAll(filepath.Join(dir, "node_modules"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "node_modules", ".modules.yaml"), []byte(tc.body), 0o644); err != nil {
				t.Fatal(err)
			}
			if got := projectStoreDir(dir); got != tc.want {
				t.Fatalf("projectStoreDir = %q, want %q", got, tc.want)
			}
		})
	}
	if got := projectStoreDir(t.TempDir()); got != "" {
		t.Fatalf("no node_modules: got %q", got)
	}
}
