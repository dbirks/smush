package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFixture(t *testing.T) {
	f, err := start()
	if err != nil {
		t.Fatal(err)
	}
	defer f.close()
	path := filepath.Join(t.TempDir(), "descriptor.json")
	if err := writeDescriptor(path, f.desc); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var d descriptor
	if err := json.Unmarshal(raw, &d); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(d.PairingCode, "smush://pair?") || d.AppUUID == "" || d.AdminToken == "" || d.Certificate == "" {
		t.Fatalf("incomplete descriptor")
	}
	var apps struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	if err := f.call("GET", "/apps", nil, d.AdminToken, &apps); err != nil {
		t.Fatal(err)
	}
	if len(apps.Items) != 1 || apps.Items[0].ID != d.AppUUID {
		t.Fatalf("unexpected apps: %+v", apps)
	}
	var generation struct {
		Manifest struct {
			Targets []string `json:"targets"`
		} `json:"manifest"`
	}
	if err := f.call("GET", "/apps/"+d.AppUUID+"/generations/1", nil, d.AdminToken, &generation); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"android", "ios"} {
		found := false
		for _, got := range generation.Manifest.Targets {
			found = found || got == target
		}
		if !found {
			t.Errorf("manifest missing target %q: %v", target, generation.Manifest.Targets)
		}
	}
}
