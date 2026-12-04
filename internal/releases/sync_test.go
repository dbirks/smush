package releases

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/appconfig"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

func TestSyncRollbackAndArtifactRetention(t *testing.T) {
	s := newDeployStack(t)
	s.devices()
	app := testAppUUID()
	insertApp(t, s.db, app, "com.example.sync")
	first := s.generation(app, []string{"watchos"}, "first", "one")
	second := s.generation(app, []string{"watchos"}, "second", "two")
	if err := s.store.SetPinned(s.ctx, app, 1, true); err != nil {
		t.Fatal(err)
	}
	s.clk.Advance(2 * time.Hour)
	if _, err := s.objs.GC(s.ctx, time.Hour, nil, false); err != nil {
		t.Fatal(err)
	}
	for _, g := range []*Generation{first, second} {
		r, _, err := s.objs.Open(s.ctx, g.BundleObject)
		if err != nil {
			t.Fatal(err)
		}
		r.Close()
	}
	DeployRoutes(s.dep, s.store, s.objs)
	one, err := s.dep.Deploy(s.ctx, devWatch, app, 1, "test", false)
	if err != nil {
		t.Fatal(err)
	}
	two, err := s.dep.Deploy(s.ctx, devWatch, app, 2, "test", false)
	if err != nil {
		t.Fatal(err)
	}
	syncer := NewSync(s.db, s.store, s.signer, s.dep, s.objs, s.clk.Now)
	payload, err := syncer.Sync(s.ctx, devWatch)
	if err != nil {
		t.Fatal(err)
	}
	apps := payload["apps"].([]syncApp)
	if len(apps) != 1 || apps[0].Deployment.Sequence != two.Sequence || apps[0].Release.Signature != second.Signature {
		t.Fatalf("sync apps: %+v", apps)
	}
	if apps[0].Deployment.Status != DeployQueued {
		t.Fatalf("initial sync status = %q", apps[0].Deployment.Status)
	}
	if _, err := s.dep.Ack(s.ctx, devWatch, Ack{AppID: app, Sequence: one.Sequence, Status: DeployDownloading}); err == nil {
		t.Fatal("accepted stale ack")
	}
	for _, status := range []string{DeployDownloading, DeployActivating, DeployHealthy} {
		ack := Ack{AppID: app, Sequence: two.Sequence, Status: status}
		if status == DeployHealthy {
			ack.ObservedGeneration = &two.DesiredGeneration
		}
		got, err := s.dep.Ack(s.ctx, devWatch, ack)
		if err != nil {
			t.Fatal(err)
		}
		if status == DeployHealthy && (got.ObservedGeneration == nil || *got.ObservedGeneration != 2) {
			t.Fatalf("observation: %+v", got)
		}
	}
	payload, err = syncer.Sync(s.ctx, devWatch)
	if err != nil {
		t.Fatal(err)
	}
	if got := payload["apps"].([]syncApp)[0].Deployment.Status; got != DeployHealthy {
		t.Fatalf("sync status = %q, want healthy", got)
	}
	validateDeviceSyncSchema(t, payload)
	rollback, err := s.dep.Rollback(s.ctx, devWatch, app, 1, "test")
	if err != nil {
		t.Fatal(err)
	}
	if rollback.Sequence != two.Sequence+1 {
		t.Fatalf("rollback sequence %d", rollback.Sequence)
	}
	if _, err := s.dep.Ack(s.ctx, devWatch, Ack{AppID: app, Sequence: two.Sequence, Status: DeployRolledBack, Detail: "fallback"}); err == nil {
		t.Fatal("accepted replay")
	}
	if err := os.Remove(s.objs.Path(second.BundleObject)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.dep.Deploy(s.ctx, devWatch, app, 2, "test", false); err == nil {
		t.Fatal("accepted deployment with missing artifact")
	}
}

func TestDeviceSyncSchemaAndRotations(t *testing.T) {
	s := newDeployStack(t)
	s.devices()
	app := testAppUUID()
	insertApp(t, s.db, app, "com.example.schema")
	s.generation(app, []string{"watchos"}, "first", "one")
	if _, err := s.dep.Deploy(s.ctx, devWatch, app, 1, "test", false); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.signer.Rotate(s.ctx); err != nil {
		t.Fatal(err)
	}
	syncer := NewSync(s.db, s.store, s.signer, s.dep, s.objs, s.clk.Now)
	syncer.UseExtender(func(_ context.Context, _ string, resp map[string]any) error {
		resp["grants"] = []map[string]string{{"appId": app, "capability": "launcher", "decision": "allow"}}
		return nil
	})
	payload, err := syncer.Sync(s.ctx, devWatch)
	if err != nil {
		t.Fatal(err)
	}
	validateDeviceSyncSchema(t, payload)
	data, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	var wire struct {
		TrustRotations []struct {
			Statement string `json:"statement"`
			Signature string `json:"signature"`
		} `json:"trustRotations"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		t.Fatal(err)
	}
	chain, err := s.signer.RotationStatements(s.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(wire.TrustRotations) != 1 || wire.TrustRotations[0].Statement != string(chain[0].Statement) || wire.TrustRotations[0].Signature != chain[0].Signature {
		t.Fatalf("rotation mismatch: %+v", wire)
	}
}

func validateDeviceSyncSchema(t *testing.T, payload map[string]any) []byte {
	t.Helper()
	data, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	schemaData, err := os.ReadFile("../../protocol/schemas/device-sync.v1.json")
	if err != nil {
		t.Fatal(err)
	}
	schemaDoc, err := jsonschema.UnmarshalJSON(bytes.NewReader(schemaData))
	if err != nil {
		t.Fatal(err)
	}
	compiler := jsonschema.NewCompiler()
	compiler.AssertFormat()
	const schemaURL = "https://smush.local/schemas/device-sync.v1.json"
	if err := compiler.AddResource(schemaURL, schemaDoc); err != nil {
		t.Fatal(err)
	}
	schema, err := compiler.Compile(schemaURL)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if err := schema.Validate(doc); err != nil {
		t.Fatalf("response: %s\n%v", data, err)
	}
	return data
}

func (s *deployStack) generationWithConfig(appUUID, appID string, configSchema json.RawMessage) *Generation {
	s.t.Helper()
	m := testManifest(appUUID, 0)
	m.AppID = appID
	m.Targets = []string{"watchos", "ios"}
	m.EntryObject = s.putObject("entry-" + appID)
	m.EntryBytes = int64(len("entry-" + appID))
	for i := range m.Assets {
		content := "fixture asset " + appID + " " + m.Assets[i].Path
		m.Assets[i].Hash = s.putObject(content)
		m.Assets[i].Bytes = int64(len(content))
	}
	m.SourceObject = ""
	m.ConfigSchema = configSchema
	g, err := s.store.Create(s.ctx, appUUID, m, "test@smush")
	if err != nil {
		s.t.Fatalf("create generation: %v", err)
	}
	return g
}

func TestDeviceSyncPerInstallConfig(t *testing.T) {
	s := newDeployStack(t)
	s.devices()
	cfgSvc := appconfig.New(s.db, s.clk.Now)

	appWithCfg := appUUIDs[0]
	appNoCfg := appUUIDs[1]
	appNullCfg := appUUIDs[2]
	insertApp(t, s.db, appWithCfg, "com.example.alpha")
	insertApp(t, s.db, appNoCfg, "com.example.beta")
	insertApp(t, s.db, appNullCfg, "com.example.gamma")

	cfgSchema := json.RawMessage(`{
		"type": "object",
		"properties": {
			"greeting": {"type": "string", "default": "hello"},
			"retries": {"type": "integer", "minimum": 1, "default": 3},
			"apiKey": {"type": "string", "x-smush-secret": "vault-alias"}
		},
		"required": ["greeting"]
	}`)
	s.generationWithConfig(appWithCfg, "com.example.alpha", cfgSchema)
	s.generationWithConfig(appNoCfg, "com.example.beta", nil)
	s.generationWithConfig(appNullCfg, "com.example.gamma", json.RawMessage("null"))

	for _, appID := range []string{appWithCfg, appNoCfg, appNullCfg} {
		for _, devID := range []string{devWatch, devPhone} {
			if _, err := s.dep.Deploy(s.ctx, devID, appID, 1, "test", false); err != nil {
				t.Fatal(err)
			}
		}
	}

	if _, _, err := cfgSvc.Set(s.ctx, appWithCfg, nil, cfgSchema, map[string]any{
		"greeting": "app-hello",
		"apiKey":   "vault-alpha-alias",
	}, "admin-1", false); err != nil {
		t.Fatal(err)
	}
	watchID := devWatch
	if _, _, err := cfgSvc.Set(s.ctx, appWithCfg, &watchID, cfgSchema, map[string]any{
		"greeting": "watch-hello",
		"retries":  5,
	}, "admin-1", false); err != nil {
		t.Fatal(err)
	}

	syncer := NewSync(s.db, s.store, s.signer, s.dep, s.objs, s.clk.Now)
	syncer.SetConfig(cfgSvc)

	type wireApp struct {
		AppID  string          `json:"appId"`
		Config json.RawMessage `json:"config"`
	}
	decodeApps := func(data []byte) map[string]wireApp {
		var resp struct {
			Apps []wireApp `json:"apps"`
		}
		if err := json.Unmarshal(data, &resp); err != nil {
			t.Fatal(err)
		}
		out := make(map[string]wireApp, len(resp.Apps))
		for _, a := range resp.Apps {
			out[a.AppID] = a
		}
		return out
	}

	// Device with override gets device values winning over app default, and secret alias separated.
	watchPayload, err := syncer.Sync(s.ctx, devWatch)
	if err != nil {
		t.Fatal(err)
	}
	watchApps := decodeApps(validateDeviceSyncSchema(t, watchPayload))
	if len(watchApps[("com.example.beta")].Config) != 0 {
		t.Fatalf("expected no config when schema absent, got %s", watchApps["com.example.beta"].Config)
	}
	if len(watchApps[("com.example.gamma")].Config) != 0 {
		t.Fatalf("expected no config when schema is null, got %s", watchApps["com.example.gamma"].Config)
	}
	var watchCfg syncAppConfig
	if err := json.Unmarshal(watchApps["com.example.alpha"].Config, &watchCfg); err != nil {
		t.Fatalf("unmarshal watch config: %v", err)
	}
	wantWatchVals := map[string]any{"greeting": "watch-hello", "retries": float64(5)}
	if watchCfg.Version != 2 || !reflect.DeepEqual(watchCfg.Values, wantWatchVals) || !reflect.DeepEqual(watchCfg.Aliases, map[string]string{"apiKey": "vault-alpha-alias"}) {
		t.Fatalf("watch config = %+v", watchCfg)
	}

	// Second device with no device override gets app default + schema default.
	phonePayload, err := syncer.Sync(s.ctx, devPhone)
	if err != nil {
		t.Fatal(err)
	}
	phoneApps := decodeApps(validateDeviceSyncSchema(t, phonePayload))
	var phoneCfg syncAppConfig
	if err := json.Unmarshal(phoneApps["com.example.alpha"].Config, &phoneCfg); err != nil {
		t.Fatalf("unmarshal phone config: %v", err)
	}
	wantPhoneVals := map[string]any{"greeting": "app-hello", "retries": float64(3)}
	if phoneCfg.Version != 1 || !reflect.DeepEqual(phoneCfg.Values, wantPhoneVals) || !reflect.DeepEqual(phoneCfg.Aliases, map[string]string{"apiKey": "vault-alpha-alias"}) {
		t.Fatalf("phone config = %+v", phoneCfg)
	}

	// Schema-invalid stored value for one app must omit config for that app, log warning, and not fail sync.
	if _, err := s.db.Exec(
		`INSERT INTO app_configs(id, app_id, device_id, version, values_json, created_by, created_at) VALUES(?,?,?,?,?,?,?)`,
		"bad-cfg-row", appWithCfg, devWatch, 99, `{"retries": 0}`, "admin-1", "2026-01-02T03:04:05Z",
	); err != nil {
		t.Fatal(err)
	}
	// Also give gamma a valid configSchema in generation 2 so we verify other apps still receive config.
	gammaSchema := json.RawMessage(`{"type":"object","properties":{"mode":{"type":"string","default":"auto"}}}`)
	s.generationWithConfig(appNullCfg, "com.example.gamma", gammaSchema)
	if _, err := s.dep.Deploy(s.ctx, devWatch, appNullCfg, 2, "test", false); err != nil {
		t.Fatal(err)
	}

	var logBuf bytes.Buffer
	syncer.Log(slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelWarn})))
	errPayload, err := syncer.Sync(s.ctx, devWatch)
	if err != nil {
		t.Fatalf("sync failed when one app config was invalid: %v", err)
	}
	errApps := decodeApps(validateDeviceSyncSchema(t, errPayload))
	if len(errApps["com.example.alpha"].Config) != 0 {
		t.Fatalf("invalid config must be omitted, got %s", errApps["com.example.alpha"].Config)
	}
	var gammaCfg syncAppConfig
	if err := json.Unmarshal(errApps["com.example.gamma"].Config, &gammaCfg); err != nil {
		t.Fatalf("other app config should still be sent: %v", err)
	}
	if gammaCfg.Version != 0 || gammaCfg.Values["mode"] != "auto" {
		t.Fatalf("gamma config = %+v", gammaCfg)
	}
	if !strings.Contains(logBuf.String(), "omitting config") {
		t.Fatalf("expected warning log for invalid config, got %s", logBuf.String())
	}
}
