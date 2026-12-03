package releases

import (
	"bytes"
	"context"
	"encoding/json"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"os"
	"testing"
	"time"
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
