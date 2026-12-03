package releases

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var updateBundleFixture = flag.Bool("update", false, "regenerate protocol/fixtures/bundles/counter golden files")

const counterBundleDir = "../../protocol/fixtures/bundles/counter"

// counterBundleJS is the canonical raw §6.1 protocol counter bundle shared across
// browser preview and native hosts (AC-04).
const counterBundleJS = `(function () {
  var count = 0;
  function render() {
    __smushHost.post(JSON.stringify({
      type: "ui.commit",
      protocol: 1,
      instanceId: "raw-counter-1",
      revision: count,
      root: {
        id: "scr",
        type: "Screen",
        props: { title: "Counter" },
        children: [
          {
            id: "stack",
            type: "VStack",
            props: { spacing: 10, alignment: "center" },
            children: [
              { id: "count-txt", type: "Text", props: { text: String(count), testId: "count-value", style: { fontSize: "largeTitle", fontWeight: "bold" } }, children: [] },
              { id: "inc-btn", type: "Button", props: { label: "Increment", role: "primary", onPress: "h1", testId: "increment" }, children: [] }
            ]
          }
        ]
      }
    }));
  }
  globalThis.__smushGuest = {
    start: function () {
      __smushHost.post(JSON.stringify({ type: "ready", entryKind: "script" }));
      render();
    },
    receive: function (raw) {
      var msg = JSON.parse(raw);
      if (msg.type === "ui.event" && msg.handlerId === "h1") {
        count += 1;
        render();
      }
    }
  };
})();
`

func counterBundleFiles(t *testing.T) (map[string][]byte, ed25519.PublicKey) {
	t.Helper()
	priv := loadTestKey(t)
	pub := priv.Public().(ed25519.PublicKey)
	bundleBytes := []byte(counterBundleJS)

	m := &Manifest{
		SchemaVersion:         SchemaVersion,
		AppID:                 "dev.smush.demo.counter",
		AppUUID:               "0a1b2c3d-0e0f-4114-8114-0d1e2f304152",
		DisplayName:           "Counter",
		Generation:            1,
		ParentGeneration:      nil,
		RuntimeRange:          ">=1.0.0 <2.0.0",
		SDKVersion:            "1.0.0",
		UIProtocolVersion:     UIProtocolVersion,
		Targets:               []string{"android", "ios", "preview", "watchos"},
		EntryKind:             "script",
		EntryObject:           hashOf(bundleBytes),
		EntryBytes:            int64(len(bundleBytes)),
		Assets:                []Asset{},
		RequestedCapabilities: []string{},
		StorageSchemaVersion:  0,
		CreatedAt:             "2026-12-03T00:00:00Z",
	}
	mustValid(t, m)
	// canonicalValue preserves empty non-nil slices ([]Asset{}, []string{}) as []
	// rather than null (normalize/sortedStrings in canonical.go collapses empty slices to nil).
	canonical, err := canonicalValue(m)
	if err != nil {
		t.Fatalf("canonicalValue: %v", err)
	}

	sr := SignedRelease{
		Manifest:  string(canonical),
		Signature: base64.StdEncoding.EncodeToString(ed25519.Sign(priv, canonical)),
		KeyID:     KeyID(pub),
		Alg:       Alg,
	}

	return map[string][]byte{
		"bundle.js":           bundleBytes,
		"release.signed.json": mustMarshalIndent(sr),
	}, pub
}

func TestBundleFixture(t *testing.T) {
	update := *updateBundleFixture || os.Getenv("SMUSH_UPDATE_FIXTURES") != ""
	files, pub := counterBundleFiles(t)

	if update {
		if err := os.MkdirAll(counterBundleDir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", counterBundleDir, err)
		}
		for name, want := range files {
			path := filepath.Join(counterBundleDir, name)
			if err := os.WriteFile(path, want, 0o644); err != nil {
				t.Fatalf("write %s: %v", path, err)
			}
		}
	}

	readme := string(readFile(t, filepath.Join(counterBundleDir, "README.md")))
	if !strings.Contains(readme, "TEST ONLY") {
		t.Fatal("bundle fixture README must label the signing key TEST ONLY")
	}

	for _, name := range []string{"bundle.js", "release.signed.json"} {
		path := filepath.Join(counterBundleDir, name)
		got := readFile(t, path)
		want := files[name]
		if !bytes.Equal(got, want) {
			t.Errorf("bundle fixture %s differs; regenerate with `go test ./internal/releases/ -run BundleFixture -update`\n got:\n%s\nwant:\n%s", name, got, want)
		}
	}

	bundleBytes := readFile(t, filepath.Join(counterBundleDir, "bundle.js"))
	signedBytes := readFile(t, filepath.Join(counterBundleDir, "release.signed.json"))
	sr, err := ParseSignedRelease(signedBytes)
	if err != nil {
		t.Fatalf("ParseSignedRelease: %v", err)
	}
	m := mustVerify(t, sr, map[string]ed25519.PublicKey{KeyID(pub): pub})
	if m.EntryObject != hashOf(bundleBytes) {
		t.Errorf("entryObject = %s, want %s", m.EntryObject, hashOf(bundleBytes))
	}
	if m.EntryBytes != int64(len(bundleBytes)) {
		t.Errorf("entryBytes = %d, want %d", m.EntryBytes, len(bundleBytes))
	}
}
