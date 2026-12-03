package permissions

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestRegistryCopySync(t *testing.T) {
	files, err := filepath.Glob("../../protocol/capabilities/*.json")
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, f := range files {
		if filepath.Base(f) == "catalog.json" {
			continue
		}
		count++
		want, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		got, err := capabilityFiles.ReadFile("capabilities/" + filepath.Base(f))
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("registry copy differs: %s: %v", f, err)
		}
	}
	entries, err := capabilityFiles.ReadDir("capabilities")
	if err != nil || len(entries) != count {
		t.Fatalf("registry copy count mismatch: %v", err)
	}
}
