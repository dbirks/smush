package releases

// coverage6_test.go covers the device-facing surface (GET /device/sync, POST
// /device/ack, GET /objects/{hash}) under server-side damage: A-03 trust metadata that
// cannot be read, B-04 generations that cannot be offered, the SEC IDOR object
// allow-list, and M6-001 wire caps. The route/multipart helpers live in
// coverage4_test.go.

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/testutil"
)

// --- device surface ---------------------------------------------------------

func TestCov4SyncRefusals(t *testing.T) {
	ctx := context.Background()

	// A blank device id never touches the database.
	s := cov2StackWithApp(t, testAppUUID(), "com.example.cov4sync")
	if _, err := objSync(s).Sync(ctx, "   "); problemCode(err) != httpx.CodeInvalidArgument {
		t.Errorf("Sync(blank device) = %v, want INVALID_ARGUMENT", err)
	}

	// The server id identifies the payload; without it there is no answer (A-03), and
	// the failure is what the route returns.
	brokenID := objSync(s)
	brokenID.ServerID = func(context.Context) (string, error) {
		return "", httpx.Errorf(httpx.CodeUnavailable, "cov4: no server id")
	}
	if _, err := brokenID.Sync(ctx, devWatch); problemCode(err) != httpx.CodeUnavailable {
		t.Errorf("Sync with a failing ServerID = %v, want the injected UNAVAILABLE", err)
	}
	rec := call(t, objHandler(brokenID, objDevice(devWatch)), http.MethodGet, "/api/v1/device/sync", nil, "")
	cov2WantCode(t, "sync route with a broken server id", rec, httpx.CodeUnavailable)

	// The trust root cannot be read: a device must not get a payload it cannot verify.
	brokenChain := objSync(s)
	if _, err := s.db.Exec(`DROP TABLE signing_keys`); err != nil {
		t.Fatal(err)
	}
	if _, err := brokenChain.Sync(ctx, devWatch); problemCode(err) != httpx.CodeInternal {
		t.Errorf("Sync with a broken chain = %v, want INTERNAL", err)
	}

	// A chain that points at a predecessor that does not exist cannot be authorised
	// either (M6-001: the retained window has to be contiguous).
	s2 := cov2StackWithApp(t, appUUIDs[1], "com.example.cov4rot")
	if _, _, err := s2.signer.EnsureKey(s2.ctx); err != nil {
		t.Fatal(err)
	}
	rotateTo(t, s2.signer, s2.clk, s2.ctx, 1)
	if _, err := s2.db.Exec(`UPDATE signing_keys SET rotated_from = 'cov4-broken-link'`); err != nil {
		t.Fatal(err)
	}
	if _, err := objSync(s2).Sync(s2.ctx, devWatch); problemCode(err) != httpx.CodeInternal {
		t.Errorf("Sync with an unresolvable chain = %v, want INTERNAL", err)
	}

	// Deployments unreadable.
	s3 := cov2StackWithApp(t, appUUIDs[2], "com.example.cov4dep")
	if _, err := s3.db.Exec(`DROP TABLE deployments`); err != nil {
		t.Fatal(err)
	}
	if _, err := objSync(s3).Sync(s3.ctx, devWatch); problemCode(err) != httpx.CodeInternal {
		t.Errorf("Sync with no deployments table = %v, want INTERNAL", err)
	}

	// An extender that fails aborts the whole payload (P-01: a device must never see
	// a response with missing grants).
	strict := objSync(s3)
	strict.UseExtender(func(context.Context, string, map[string]any) error {
		return httpx.Errorf(httpx.CodeInternal, "cov4: extender failed")
	})
	if _, err := strict.Sync(s3.ctx, devWatch); problemCode(err) != httpx.CodeInternal {
		t.Errorf("Sync with a failing extender = %v, want INTERNAL", err)
	}

	// checkSyncCaps refuses a field that is not an array and an over-cap array
	// (M6-001: fail loudly rather than emit an invalid wire response).
	if err := checkSyncCaps(map[string]any{"grants": 5}); problemCode(err) != httpx.CodeInternal {
		t.Errorf("checkSyncCaps(non-array) = %v, want INTERNAL", err)
	}
	if err := checkSyncCaps(map[string]any{"grants": make([]any, 513)}); err == nil ||
		!strings.Contains(err.Error(), "512") {
		t.Errorf("checkSyncCaps(over cap) = %v, want the cap message", err)
	}
	if err := checkSyncCaps(map[string]any{"apps": make([]any, 2001)}); err == nil ||
		!strings.Contains(err.Error(), "apps") {
		t.Errorf("checkSyncCaps(over-cap apps) = %v, want the field name", err)
	}
}

func TestCov4SyncSkipsBrokenDeployments(t *testing.T) {
	s := cov2StackWithApp(t, testAppUUID(), "com.example.cov4skip")
	syncer := objSync(s)
	ctx := context.Background()
	s.generation(testAppUUID(), []string{"watchos"}, "cov4 skip bundle")
	objDeploy(t, s, devWatch, testAppUUID(), 1)

	// The generation the device is being asked to run is gone: that app is skipped and
	// the rest of the catalogue is still served (B-04: one unreadable generation must
	// not withhold a device's other apps).
	if _, err := s.db.Exec(`DELETE FROM generations WHERE app_id = ?`, testAppUUID()); err != nil {
		t.Fatal(err)
	}
	var logged strings.Builder
	syncer.Log(newCov4Logger(&logged))
	resp, err := syncer.Sync(ctx, devWatch)
	if err != nil {
		t.Fatalf("Sync with a missing generation: %v", err)
	}
	if apps := resp["apps"].([]syncApp); len(apps) != 0 {
		t.Errorf("apps = %v, want the broken deployment skipped", apps)
	}
	if !strings.Contains(logged.String(), "skipping deployment") {
		t.Errorf("the skip was not logged: %s", logged.String())
	}

	// The row exists but is not a manifest: same skip, different logged reason.
	s.generation(testAppUUID(), []string{"watchos"}, "cov4 sync bundle")
	objDeploy(t, s, devWatch, testAppUUID(), 1)
	if _, err := s.db.Exec(`UPDATE generations SET manifest_json = 'nope'`); err != nil {
		t.Fatal(err)
	}
	logged.Reset()
	if _, err := syncer.Sync(ctx, devWatch); err != nil {
		t.Errorf("Sync with a corrupt stored manifest: %v", err)
	}
	if !strings.Contains(logged.String(), "corrupt manifest") {
		t.Errorf("a corrupt manifest was not logged as the reason: %s", logged.String())
	}

	// The deployment rows themselves become unreadable: that is a server-side failure,
	// not an empty catalogue.
	if _, err := s.db.Exec(`UPDATE deployments SET is_rollback = 'maybe'`); err != nil {
		t.Fatal(err)
	}
	_, err = syncer.Sync(ctx, devWatch)
	mustCode(t, err, httpx.CodeInternal)
}

func TestCov4SyncConfigAndObjectEdges(t *testing.T) {
	s := cov2StackWithApp(t, testAppUUID(), "com.example.cov4cfg")
	// A generation with a config schema, served to a device, with a config service that
	// answers with nothing at all: the payload carries empty objects, because a device
	// distinguishes "no values" from "field missing" (CFG-01, AC-28).
	m := testManifest(testAppUUID(), 0)
	m.ConfigSchema = json.RawMessage(`{"type":"object","properties":{},"additionalProperties":false}`)
	m.Targets = []string{"watchos"}
	m.EntryObject = s.putObject("cov4 cfg bundle")
	m.EntryBytes = int64(len("cov4 cfg bundle"))
	m.Assets = []Asset{}
	if _, err := s.store.Create(s.ctx, testAppUUID(), m, "admin"); err != nil {
		t.Fatal(err)
	}
	objDeploy(t, s, devWatch, testAppUUID(), 1)
	syncer := objSync(s)
	syncer.SetConfig(cov2EmptyConfig{})
	resp, err := syncer.Sync(s.ctx, devWatch)
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	apps := resp["apps"].([]syncApp)
	if len(apps) != 1 {
		t.Fatalf("apps = %d entries, want one", len(apps))
	}
	if apps[0].Config == nil {
		t.Fatal("config was omitted although the app declares a config schema")
	}
	if apps[0].Config.Values == nil || len(apps[0].Config.Values) != 0 {
		t.Errorf("config.values = %#v, want an empty object", apps[0].Config.Values)
	}
	if apps[0].Config.Aliases == nil || len(apps[0].Config.Aliases) != 0 {
		t.Errorf("config.aliases = %#v, want an empty object", apps[0].Config.Aliases)
	}

	// A config service that fails leaves the app entry intact (the device keeps the
	// values it has) and logs the reason.
	var logged strings.Builder
	broken := objSync(s)
	broken.SetConfig(cov2EmptyConfig{err: errors.New("cov4: config down")})
	broken.Log(newCov4Logger(&logged))
	if _, err := broken.Sync(s.ctx, devWatch); err != nil {
		t.Errorf("Sync with a failing config service: %v", err)
	}
	if !strings.Contains(logged.String(), "omitting config") {
		t.Errorf("the config failure was not logged: %s", logged.String())
	}

	// The backend object of a deployed generation is listed with the size the object
	// store reports; when the store cannot open it the size is 0 — an unavailable
	// object must not withhold the whole sync payload.
	rich := objRichGeneration(t, s, testAppUUID(), "cov4 rich entry")
	if _, err := s.db.Exec(`UPDATE deployments SET desired_generation = ? WHERE device_id = ?`,
		rich.Generation, devWatch); err != nil {
		t.Fatal(err)
	}
	strict := NewSync(s.db, s.store, s.signer, s.dep,
		cov2FailingObjects{openErr: errors.New("cov4: object gone")}, s.clk.Now)
	resp2, err := strict.Sync(s.ctx, devWatch)
	if err != nil {
		t.Fatalf("Sync with an unreadable backend object: %v", err)
	}
	var sawBackend bool
	for _, a := range resp2["apps"].([]syncApp) {
		for _, o := range a.Objects {
			if o.Kind == ObjectKindBackend {
				sawBackend = true
				if o.Bytes != 0 {
					t.Errorf("backend object bytes = %d, want 0 when the store cannot open it", o.Bytes)
				}
			}
		}
	}
	if !sawBackend {
		t.Error("the backend object was not listed at all")
	}

	// GET /objects/{hash} for a device whose deployment rows cannot be listed answers
	// INTERNAL rather than falling back to an empty allow-list (SEC: never answer as
	// if the check had succeeded).
	dropped := cov2StackWithApp(t, testAppUUID(), "com.example.cov4obj")
	dropped.generation(testAppUUID(), []string{"watchos"}, "cov4 obj bundle")
	objDeploy(t, dropped, devWatch, testAppUUID(), 1)
	h := objHandler(objSync(dropped), objDevice(devWatch))
	if _, err := dropped.db.Exec(`DROP TABLE deployments`); err != nil {
		t.Fatal(err)
	}
	rec := objGet(t, h, fakeHash("whatever"))
	cov2WantCode(t, "object allow-list with a broken deployments table", rec, httpx.CodeInternal)
}

func TestCov4AckAndObjectRouteShape(t *testing.T) {
	s := cov2StackWithApp(t, testAppUUID(), "com.example.cov4ack")
	s.generation(testAppUUID(), []string{"watchos"}, "cov4 ack route bundle")
	dep := objDeploy(t, s, devWatch, testAppUUID(), 1)
	h := objHandler(objSync(s), objDevice(devWatch))

	rec := call(t, h, http.MethodPost, "/api/v1/device/ack", jsonBody(`{`), "application/json")
	cov2WantCode(t, "malformed ack body", rec, httpx.CodeInvalidArgument)

	// An unauthenticated caller is refused before the body is read.
	open := routeMux(SyncRoutes(objSync(s)), &httpx.Actor{Kind: httpx.ActorAnonymous})
	rec = call(t, open, http.MethodPost, "/api/v1/device/ack",
		jsonBody(`{"appUuid":"`+testAppUUID()+`","sequence":1,"status":"downloading"}`), "application/json")
	cov2WantCode(t, "anonymous ack", rec, httpx.CodeUnauthenticated)
	rec = call(t, open, http.MethodGet, "/api/v1/objects/"+fakeHash("x"), nil, "")
	cov2WantCode(t, "anonymous object fetch", rec, httpx.CodeUnauthenticated)

	// The object endpoint answers FORBIDDEN for an admin without the dev scope, and
	// INVALID_ARGUMENT for a hash that is not a hash.
	plain := objHandler(objSync(s), objAdmin("deploy"))
	rec = objGet(t, plain, fakeHash("cov4-admin-object"))
	cov2WantCode(t, "admin object fetch without the dev scope", rec, httpx.CodeForbidden)
	devScope := objHandler(objSync(s), objAdmin("dev"))
	rec = objGet(t, devScope, "sha256:not-a-hash")
	cov2WantCode(t, "malformed object hash", rec, httpx.CodeInvalidArgument)
	rec = objGet(t, devScope, fakeHash("never-deployed"))
	cov2WantCode(t, "dev-scope fetch of an unknown object", rec, httpx.CodeNotFound)

	// The device may fetch what its live deployment lists; a hash from another app is
	// NOT_FOUND (SEC IDOR).
	m := objManifest(t, mustGeneration(t, s, 1))
	objFetchOK(t, h, m.EntryObject, "cov4 ack route bundle")
	other := fakeHash("some other app's bundle")
	objNotFound(t, h, other, "object of another app")
	// The object the store cannot serve at all is a NOT_FOUND from the store.
	if _, err := s.db.Exec(`UPDATE deployments SET desired_generation = 99 WHERE id = ?`, dep.ID); err != nil {
		t.Fatal(err)
	}
	objNotFound(t, h, m.EntryObject, "object of an unreadable generation")
}

func mustGeneration(t *testing.T, s *deployStack, gen int64) *Generation {
	t.Helper()
	g, err := s.store.Get(s.ctx, testAppUUID(), gen)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func TestCov4ServerIDFallsBackToEmpty(t *testing.T) {
	db := newDB(t)
	clk := testutil.NewClock()
	signer := NewSigner(db, t.TempDir()+"/keys", clk.Now)
	st := NewStore(db, signer, clk.Now)
	h := NewSync(db, st, signer, NewDeployer(db, st, clk.Now), cov2FailingObjects{}, clk.Now)
	ctx := context.Background()

	// A database with no servers row answers an empty id rather than an error: the api
	// wiring supplies store.EnsureServer's id, and /device/sync must work either way.
	id, err := h.serverID(ctx)
	if err != nil {
		t.Fatalf("serverID on an uninitialised database: %v", err)
	}
	if id != "" {
		t.Errorf("serverID = %q, want the empty string", id)
	}
	if _, err := db.Exec(`INSERT INTO servers (id, protocol_version, created_at)
		VALUES ('cov4-server', 1, '2026-01-02T03:04:05Z')`); err != nil {
		t.Fatal(err)
	}
	if id, err := h.serverID(ctx); err != nil || id != "cov4-server" {
		t.Errorf("serverID = %q, %v, want the stored id", id, err)
	}
	// A broken servers table is INTERNAL: sync must not lie about who it is.
	if _, err := db.Exec(`DROP TABLE servers`); err != nil {
		t.Fatal(err)
	}
	if _, err := h.serverID(ctx); problemCode(err) != httpx.CodeInternal {
		t.Errorf("serverID with no table = %v, want INTERNAL", err)
	}
}

func TestCov4TrustRootSurvivesRotation(t *testing.T) {
	// A guard against swallowing key errors: a signed release from a healthy server
	// verifies, and after a rotation the retired key stays verifiable while it is
	// inside the retained window (M6-001).
	ctx := context.Background()
	db := newDB(t)
	insertApp(t, db, testAppUUID(), "com.example.cov4trust")
	keys := t.TempDir() + "/keys"
	signer := NewSigner(db, keys, testutil.NewClock().Now)
	st := NewStore(db, signer, testutil.NewClock().Now)
	g, err := st.Create(ctx, testAppUUID(), testManifest(testAppUUID(), 0), "admin")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Verify(g.Signed(), trustMap(t, signer)); err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if _, _, err := signer.Rotate(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := Verify(g.Signed(), trustMap(t, signer)); err != nil {
		t.Errorf("Verify after one rotation = %v, want the retired key to still be trusted", err)
	}
	var retired, pubB64 string
	if err := db.QueryRow(`SELECT key_id, public_key FROM signing_keys WHERE status = 'retired'`).
		Scan(&retired, &pubB64); err != nil {
		t.Fatal(err)
	}
	raw, err := base64.StdEncoding.DecodeString(pubB64)
	if err != nil || len(raw) != ed25519.PublicKeySize {
		t.Fatalf("retired public key: %v", err)
	}
	// The private file is server state; deleting it must not stop a device that pinned
	// the retired key from verifying the release it already has.
	if err := os.Remove(filepath.Join(keys, retired+KeyFileSuffix)); err != nil {
		t.Fatal(err)
	}
	trust := map[string]ed25519.PublicKey{retired: ed25519.PublicKey(raw)}
	if _, err := Verify(g.Signed(), trust); err != nil {
		t.Errorf("device-side Verify with the retired key only = %v, want success", err)
	}
	// The server itself can no longer use that key.
	if _, err := signer.activeByID(ctx, retired); err == nil {
		t.Error("activeByID for a key whose file is gone = nil, want an error")
	}
}

// TestCov4SyncBeforeTheFirstKey exercises the one server state every fresh
// instance passes through: a control database with no signing key yet, and a device
// asking for its catalogue. The sync must answer something a device can act on — an
// empty app list with the server's own trust metadata — and must not take the
// process down with it.
func TestCov4SyncBeforeTheFirstKey(t *testing.T) {
	db := newDB(t)
	clk := testutil.NewClock()
	signer := NewSigner(db, t.TempDir()+"/keys", clk.Now)
	st := NewStore(db, signer, clk.Now)
	h := NewSync(db, st, signer, NewDeployer(db, st, clk.Now), cov2FailingObjects{}, clk.Now)
	resp, err := h.Sync(context.Background(), devWatch)
	if err != nil {
		t.Fatalf("Sync before the first key = %v, want an empty payload", err)
	}
	if apps, ok := resp["apps"].([]syncApp); !ok || len(apps) != 0 {
		t.Errorf("apps = %#v, want an empty list", resp["apps"])
	}
}
