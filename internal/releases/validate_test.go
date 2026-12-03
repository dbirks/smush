package releases

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/dbirks/smush/internal/httpx"
)

func TestValidateManifestAcceptsGoodManifest(t *testing.T) {
	mustValid(t, testManifest(testAppUUID(), 1))
	m := testManifest(testAppUUID(), 1)
	m.DisplayName = ""
	m.ParentGeneration = nil
	m.Targets = []string{"preview"}
	m.EntryKind = "script"
	m.Assets = []Asset{}
	m.Backend = &Backend{Kind: "none"}
	m.SourceObject = fakeHash("source.tar")
	m.ConfigSchema = json.RawMessage(`{"type":"object"}`)
	mustValid(t, m)
}

func TestValidateManifestSchemaViolations(t *testing.T) {
	cases := []struct {
		name       string
		mutate     func(*Manifest)
		wantPrefix string
	}{
		{"schema version", func(m *Manifest) { m.SchemaVersion = 2 }, "schemaVersion"},
		{"ui protocol", func(m *Manifest) { m.UIProtocolVersion = 2 }, "uiProtocolVersion"},
		{"app id needs a dot", func(m *Manifest) { m.AppID = "nodot" }, "appId"},
		{"app id too long", func(m *Manifest) { m.AppID = "com." + strings.Repeat("a", 200) }, "appId"},
		{"app uuid", func(m *Manifest) { m.AppUUID = "not-a-uuid" }, "appUuid"},
		{"display name too long", func(m *Manifest) { m.DisplayName = strings.Repeat("x", 65) }, "displayName"},
		{"generation zero", func(m *Manifest) { m.Generation = 0 }, "generation"},
		{"parent zero", func(m *Manifest) { zero := int64(0); m.ParentGeneration = &zero }, "parentGeneration"},
		{"runtime range too long", func(m *Manifest) { m.RuntimeRange = strings.Repeat(">", 65) }, "runtimeRange"},
		{"sdk version", func(m *Manifest) { m.SDKVersion = "1.0" }, "sdkVersion"},
		{"unknown target", func(m *Manifest) { m.Targets = []string{"watchos", "webos"} }, "targets"},
		{"no targets", func(m *Manifest) { m.Targets = []string{} }, "targets"},
		{"duplicate targets", func(m *Manifest) { m.Targets = []string{"ios", "ios"} }, "targets"},
		{"entry kind", func(m *Manifest) { m.EntryKind = "wasm" }, "entryKind"},
		{"entry object hash", func(m *Manifest) { m.EntryObject = "md5:00" }, "entryObject"},
		{"entry bytes zero", func(m *Manifest) { m.EntryBytes = 0 }, "entryBytes"},
		{"asset hash", func(m *Manifest) { m.Assets[0].Hash = "sha256:zz" }, "assets[0].hash"},
		{"asset bytes negative", func(m *Manifest) { m.Assets[0].Bytes = -1 }, "assets[0].bytes"},
		{"asset path traversal", func(m *Manifest) { m.Assets[0].Path = "../x" }, "assets[0].path"},
		{"capability", func(m *Manifest) { m.RequestedCapabilities = []string{"Storage.Local"} }, "requestedCapabilities"},
		{"unknown backend kind", func(m *Manifest) { m.Backend = &Backend{Kind: "docker"} }, "backend"},
		{"source object hash", func(m *Manifest) { m.SourceObject = "sha256:short" }, "sourceObject"},
		{"created at", func(m *Manifest) { m.CreatedAt = "yesterday" }, "createdAt"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := testManifest(testAppUUID(), 1)
			c.mutate(m)
			err := ValidateManifest(m)
			mustCode(t, err, httpx.CodeInvalidArgument)
			mustField(t, err, c.wantPrefix)
		})
	}
}

func TestValidateManifestSemanticChecks(t *testing.T) {
	t.Run("duplicate asset path", func(t *testing.T) {
		m := testManifest(testAppUUID(), 1)
		m.Assets[1].Path = m.Assets[0].Path
		err := ValidateManifest(m)
		mustCode(t, err, httpx.CodeInvalidArgument)
		mustField(t, err, "assets[1]")
		if !strings.Contains(err.Error(), "duplicate") {
			t.Errorf("message = %v", err)
		}
	})
	for _, path := range []string{"..", "../up", "a/./b", "/abs", `win\path`, "a//b", "./x"} {
		t.Run("path "+path, func(t *testing.T) {
			m := testManifest(testAppUUID(), 1)
			m.Assets[0].Path = path
			err := ValidateManifest(m)
			mustCode(t, err, httpx.CodeInvalidArgument)
			mustField(t, err, "assets[0].path")
		})
	}
	t.Run("asset total too large", func(t *testing.T) {
		m := testManifest(testAppUUID(), 1)
		m.Assets = []Asset{{Path: "big", Hash: fakeHash("big"), Bytes: MaxAssetsTotal}}
		m.Assets = append(m.Assets, Asset{Path: "more", Hash: fakeHash("more"), Bytes: 1024})
		err := ValidateManifest(m)
		mustCode(t, err, httpx.CodeInvalidArgument)
		mustField(t, err, "assets")
	})
	t.Run("watch entry limit", func(t *testing.T) {
		m := testManifest(testAppUUID(), 1)
		m.EntryBytes = MaxEntryBytesWatch
		mustValid(t, m)
		m.EntryBytes = MaxEntryBytesWatch + 1
		err := ValidateManifest(m)
		mustCode(t, err, httpx.CodeInvalidArgument)
		mustField(t, err, "entryBytes")
		if !strings.Contains(err.Error(), fmt.Sprint(MaxEntryBytesWatch)) {
			t.Errorf("message should name the limit: %v", err)
		}
	})
	t.Run("phone entry limit", func(t *testing.T) {
		m := testManifest(testAppUUID(), 1)
		m.Targets = []string{"ios", "android", "preview"}
		m.EntryBytes = MaxEntryBytesPhone
		mustValid(t, m)
		m.EntryBytes = MaxEntryBytesPhone + 1
		mustCode(t, ValidateManifest(m), httpx.CodeInvalidArgument)
	})
	t.Run("backend none with object", func(t *testing.T) {
		m := testManifest(testAppUUID(), 1)
		m.Backend = &Backend{Kind: "none", Object: fakeHash("o")}
		mustCode(t, ValidateManifest(m), httpx.CodeInvalidArgument)
		mustField(t, ValidateManifest(m), "backend")
	})
	t.Run("nil manifest", func(t *testing.T) {
		mustCode(t, ValidateManifest(nil), httpx.CodeInvalidArgument)
	})
}

func TestEntryLimitPicksTightestTarget(t *testing.T) {
	if got := entryLimit([]string{"ios", "watchos", "preview"}); got != MaxEntryBytesWatch {
		t.Errorf("watch in target set must give the watch limit, got %d", got)
	}
	if got := entryLimit([]string{"android"}); got != MaxEntryBytesPhone {
		t.Errorf("non-watch target set must give the phone limit, got %d", got)
	}
}

func TestValidateManifestAgainstCanonicalBytes(t *testing.T) {
	// The bytes that get signed must themselves pass validation: a device only
	// ever sees the canonical form.
	m := testManifest(testAppUUID(), 7)
	b := mustCanonical(t, m)
	got := mustDecodeCanonical(t, b)
	mustValid(t, got)
	if string(mustCanonical(t, got)) != string(b) {
		t.Error("canonical bytes are not a fixed point")
	}
}

func mustDecodeCanonical(t *testing.T, b []byte) *Manifest {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	var m Manifest
	if err := dec.Decode(&m); err != nil {
		t.Fatalf("decode canonical: %v", err)
	}
	return &m
}
