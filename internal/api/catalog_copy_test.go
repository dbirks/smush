package api

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestAppleCatalogCopy(t *testing.T) {
	source := filepath.Join("..", "..", "protocol", "capabilities", "catalog.json")
	copied := filepath.Join("..", "..", "clients", "apple", "Packages", "SmushCore", "Tests", "SmushCoreTests", "Resources", "capabilities", "catalog.json")
	a, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(copied)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a, b) {
		t.Fatalf("Apple capability catalog copy differs from %s", source)
	}
}
