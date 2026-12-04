package api

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestAppleOutboxFixtureCopy(t *testing.T) {
	source := filepath.Join("..", "..", "protocol", "fixtures", "outbox-replay")
	copied := filepath.Join("..", "..", "clients", "apple", "Packages", "SmushCore", "Tests", "SmushCoreTests", "Resources", "outbox-replay")
	originals, err := os.ReadDir(source)
	if err != nil {
		t.Fatal(err)
	}
	copies, err := os.ReadDir(copied)
	if err != nil {
		t.Fatal(err)
	}
	if len(originals) != len(copies) {
		t.Fatalf("fixture counts differ: %d vs %d", len(originals), len(copies))
	}
	for i, original := range originals {
		if original.IsDir() || copies[i].IsDir() || original.Name() != copies[i].Name() {
			t.Fatalf("fixture entries differ: %s vs %s", original.Name(), copies[i].Name())
		}
		a, err := os.ReadFile(filepath.Join(source, original.Name()))
		if err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(filepath.Join(copied, original.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(a, b) {
			t.Errorf("Apple fixture differs: %s", original.Name())
		}
	}
}
