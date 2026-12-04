package build

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestProjectStoreDirReadsModulesYaml(t *testing.T) {
	root := t.TempDir()
	project := filepath.Join(root, "project")
	modules := filepath.Join(project, "node_modules")
	external := filepath.Join(root, "store", "v11")
	for _, dir := range []string{modules, external, filepath.Join(project, "store", "v11"), filepath.Join(root, "Node_Modules", "store", "v11"), filepath.Join(modules, "store", "v11")} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(filepath.Join(project, "store"), link); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, body, want string }{
		{"json", fmt.Sprintf("{\n \"storeDir\": %q,\n}\n", external), filepath.Dir(external)},
		{"yaml", "storeDir: " + external + "\n", filepath.Dir(external)},
		{"project", "storeDir: " + filepath.Join(project, "store", "v11") + "\n", ""},
		// pnpm/action-setup's store lives under ~/setup-pnpm/node_modules/.bin: outside the project, allowed.
		{"host node modules", "storeDir: " + filepath.Join(root, "Node_Modules", "store", "v11") + "\n", filepath.Join(root, "Node_Modules", "store")},
		{"project node modules", "storeDir: " + filepath.Join(modules, "store", "v11") + "\n", ""},
		{"relative", "storeDir: store/v11\n", ""},
		{"symlink", "storeDir: " + filepath.Join(link, "v11") + "\n", ""},
		{"missing", "layoutVersion: 5\n", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(filepath.Join(modules, ".modules.yaml"), []byte(tc.body), 0644); err != nil {
				t.Fatal(err)
			}
			if got := projectStoreDir(project); got != tc.want {
				t.Fatalf("projectStoreDir = %q, want %q", got, tc.want)
			}
		})
	}
	if got := projectStoreDir(t.TempDir()); got != "" {
		t.Fatalf("no node_modules: got %q", got)
	}
}
