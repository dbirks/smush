package releases

// Tests for the GET /objects/{hash} device allow-list (SEC IDOR: a device only
// reaches objects referenced by a generation currently offered to it) and for
// Deployer.PreviousHealthy (G-02 last-known-good row selection).

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/dbirks/smush/internal/httpx"
)

// --- helpers ---------------------------------------------------------------

// objSync builds a device-facing handler over a deploy stack.
func objSync(s *deployStack) *SyncHandler {
	return NewSync(s.db, s.store, s.signer, s.dep, s.objs, s.clk.Now)
}

// objHandler mounts the sync routes for one actor the way internal/api does.
func objHandler(syncer *SyncHandler, actor *httpx.Actor) http.Handler {
	return routeMux(SyncRoutes(syncer), actor)
}

func objDevice(id string) *httpx.Actor { return &httpx.Actor{Kind: httpx.ActorDevice, ID: id} }

func objAdmin(scopes ...string) *httpx.Actor {
	return &httpx.Actor{Kind: httpx.ActorAdmin, ID: "admin-1", Scopes: scopes}
}

// objGet performs GET /objects/{hash} and returns the recorder.
func objGet(t *testing.T, h http.Handler, hash string) *httptest.ResponseRecorder {
	t.Helper()
	return call(t, h, http.MethodGet, "/api/v1/objects/"+hash, nil, "")
}

// objDeploy stages a generation and returns the queued deployment row.
func objDeploy(t *testing.T, s *deployStack, deviceID, app string, gen int64) *Deployment {
	t.Helper()
	dep, err := s.dep.Deploy(s.ctx, deviceID, app, gen, "test@smush", false)
	if err != nil {
		t.Fatalf("deploy gen %d to %s: %v", gen, deviceID, err)
	}
	return dep
}

// objAckHealthy walks one deployment queued → downloading → activating → healthy.
func objAckHealthy(t *testing.T, s *deployStack, deviceID, app string, dep *Deployment) {
	t.Helper()
	for _, status := range []string{DeployDownloading, DeployActivating} {
		if err := s.ackSeq(deviceID, app, dep.Sequence, status, nil, ""); err != nil {
			t.Fatalf("ack %s: %v", status, err)
		}
	}
	obs := dep.DesiredGeneration
	if err := s.ackSeq(deviceID, app, dep.Sequence, DeployHealthy, &obs, ""); err != nil {
		t.Fatalf("ack healthy: %v", err)
	}
}

// objAckFailed walks one deployment queued → downloading → failed.
func objAckFailed(t *testing.T, s *deployStack, deviceID, app string, dep *Deployment) {
	t.Helper()
	if err := s.ackSeq(deviceID, app, dep.Sequence, DeployDownloading, nil, ""); err != nil {
		t.Fatalf("ack downloading: %v", err)
	}
	if err := s.ackSeq(deviceID, app, dep.Sequence, DeployFailed, nil, "boom"); err != nil {
		t.Fatalf("ack failed: %v", err)
	}
}

// objRichGeneration creates a generation carrying every kind of object reference:
// entry, one asset, a content-addressed backend and a source archive.
func objRichGeneration(t *testing.T, s *deployStack, appUUID, entry string) *Generation {
	t.Helper()
	m := testManifest(appUUID, 0)
	m.Targets = []string{"watchos", "ios"}
	m.EntryObject = s.putObject(entry)
	m.EntryBytes = int64(len(entry))
	m.Assets = []Asset{{Path: "assets/data.json", Hash: s.putObject("asset:data"), Bytes: int64(len("asset:data"))}}
	m.Backend = &Backend{Kind: "wasm-js", Object: s.putObject("backend-wasm-module")}
	m.SourceObject = s.putObject("source-archive.tar")
	g, err := s.store.Create(s.ctx, appUUID, m, "test@smush")
	if err != nil {
		t.Fatalf("create generation: %v", err)
	}
	return g
}

// objManifest decodes the canonical manifest stored with a generation, so tests
// read asset hashes the way the handler does.
func objManifest(t *testing.T, g *Generation) Manifest {
	t.Helper()
	var m Manifest
	if err := json.Unmarshal([]byte(g.ManifestJSON), &m); err != nil {
		t.Fatalf("decode stored manifest: %v", err)
	}
	return m
}

// objFetchOK downloads hash and checks the streamed bytes and the headers the
// handler promises a client.
func objFetchOK(t *testing.T, h http.Handler, hash, wantBody string) {
	t.Helper()
	rec := objGet(t, h, hash)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET object %s = %d: %s", hash, rec.Code, rec.Body.String())
	}
	if got := rec.Body.String(); got != wantBody {
		t.Errorf("object %s body = %q, want %q", hash, got, wantBody)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/octet-stream" {
		t.Errorf("Content-Type = %q", ct)
	}
	if got := rec.Header().Get("X-Content-SHA256"); got != hash {
		t.Errorf("X-Content-SHA256 = %q, want %q", got, hash)
	}
	if cl := rec.Header().Get("Content-Length"); cl != fmt.Sprint(int64(len(wantBody))) {
		t.Errorf("Content-Length = %q, want %d", cl, len(wantBody))
	}
}

// objNotFound asserts the endpoint answered NOT_FOUND (the single denial shape
// a device is ever given for an object it may not have).
func objNotFound(t *testing.T, h http.Handler, hash, what string) *httptest.ResponseRecorder {
	t.Helper()
	rec := objGet(t, h, hash)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("%s: GET %s = %d, want 404: %s", what, hash, rec.Code, rec.Body.String())
	}
	if code := problemCode(jsonProblem(rec)); code != httpx.CodeNotFound {
		t.Fatalf("%s: error code = %s, want %s (%s)", what, code, httpx.CodeNotFound, rec.Body.String())
	}
	return rec
}

// --- the allow-list --------------------------------------------------------

// A device gets the entry, asset and backend objects of the generation it is
// being offered, the objects of its newest healthy deployment (the release it
// would fall back to locally, G-02), and nothing else: the source archive stays
// admin-only (G-01).
func TestObjectEndpointServesObjectsOfferedToDevice(t *testing.T) {
	s := newDeployStack(t)
	s.devices()
	app := testAppUUID()
	insertApp(t, s.db, app, "com.example.objallow")

	first := s.generation(app, []string{"watchos", "ios"}, "objects v1", "icon")
	objAckHealthy(t, s, devWatch, app, objDeploy(t, s, devWatch, app, first.Generation))

	live := objRichGeneration(t, s, app, "objects v2")
	objDeploy(t, s, devWatch, app, live.Generation)

	syncer := objSync(s)
	h := objHandler(syncer, objDevice(devWatch))

	// The offered generation: entry, asset and backend.
	liveM := objManifest(t, live)
	firstM := objManifest(t, first)
	objFetchOK(t, h, liveM.EntryObject, "objects v2")
	objFetchOK(t, h, liveM.Assets[0].Hash, "asset:data")
	objFetchOK(t, h, live.BackendObject, "backend-wasm-module")

	// The newest healthy deployment is still downloadable so a local fallback
	// can re-fetch it (G-02).
	objFetchOK(t, h, firstM.EntryObject, "objects v1")
	objFetchOK(t, h, firstM.Assets[0].Hash, "asset:icon")

	// The source archive is never device-visible, even for its own app.
	objNotFound(t, h, live.SourceObject, "source archive")

	// An admin with the dev scope does get it (that is what the extract commands
	// read), and an admin without it does not get anything at all.
	admin := objHandler(syncer, objAdmin("dev"))
	objFetchOK(t, admin, live.SourceObject, "source-archive.tar")
	rec := objGet(t, objHandler(syncer, objAdmin("deploy")), live.BundleObject)
	if rec.Code != http.StatusForbidden || problemCode(jsonProblem(rec)) != httpx.CodeForbidden {
		t.Errorf("admin without dev scope: %d %s, want 403 FORBIDDEN", rec.Code, rec.Body.String())
	}
	rec = objGet(t, objHandler(syncer, nil), live.BundleObject)
	if rec.Code != http.StatusUnauthorized || problemCode(jsonProblem(rec)) != httpx.CodeUnauthenticated {
		t.Errorf("anonymous: %d %s, want 401 UNAUTHENTICATED", rec.Code, rec.Body.String())
	}

	// Everything /device/sync lists for this device is fetchable, and the payload
	// lists no hash the device could not download.
	payload, err := syncer.Sync(s.ctx, devWatch)
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	apps, ok := payload["apps"].([]syncApp)
	if !ok || len(apps) != 1 {
		t.Fatalf("sync apps = %#v", payload["apps"])
	}
	var listed []string
	for _, o := range apps[0].Objects {
		listed = append(listed, o.Hash)
		switch o.Kind {
		case ObjectKindEntry:
			objFetchOK(t, h, o.Hash, "objects v2")
		case ObjectKindAsset:
			objFetchOK(t, h, o.Hash, "asset:data")
		case ObjectKindBackend:
			objFetchOK(t, h, o.Hash, "backend-wasm-module")
		default:
			t.Errorf("unexpected object kind %q", o.Kind)
		}
	}
	if len(listed) != 3 {
		t.Errorf("sync listed %d objects (%v), want entry + asset + backend", len(listed), listed)
	}
	for _, hash := range listed {
		if hash == live.SourceObject {
			t.Errorf("sync offered the source archive for %s", hash)
		}
	}
}

// SEC IDOR: another device's object answers NOT_FOUND, in exactly the shape used
// for an object that does not exist anywhere, so the endpoint cannot be probed
// for what other devices or apps hold.
func TestObjectEndpointOtherDeviceObjectIsNotFound(t *testing.T) {
	s := newDeployStack(t)
	s.devices()
	appMine := appUUIDs[0]
	appTheirs := appUUIDs[1]
	insertApp(t, s.db, appMine, "com.example.mine")
	insertApp(t, s.db, appTheirs, "com.example.theirs")

	mine := s.generation(appMine, []string{"watchos"}, "my bundle", "mine")
	objAckHealthy(t, s, devWatch, appMine, objDeploy(t, s, devWatch, appMine, mine.Generation))
	theirs := s.generation(appTheirs, []string{"ios"}, "their bundle", "theirs")
	objAckHealthy(t, s, devPhone, appTheirs, objDeploy(t, s, devPhone, appTheirs, theirs.Generation))

	syncer := objSync(s)
	mineH := objHandler(syncer, objDevice(devWatch))
	theirsH := objHandler(syncer, objDevice(devPhone))

	// The object exists: the device it is deployed to downloads it.
	objFetchOK(t, theirsH, theirs.BundleObject, "their bundle")
	// This device may not have it, and is told so in the not-found shape.
	cross := objNotFound(t, mineH, theirs.BundleObject, "other device's object")

	// A well-formed hash that was never uploaded answers identically: same status,
	// same code, same envelope size, same message template. A prober learns nothing
	// about whether the hash is real, who holds it, or which app it belongs to.
	ghost := "sha256:" + strings.Repeat("a", 64)
	missing := objNotFound(t, mineH, ghost, "object that does not exist anywhere")
	if len(cross.Body.Bytes()) != len(missing.Body.Bytes()) {
		t.Errorf("existence leak: cross-device body %q and missing body %q differ in size",
			cross.Body.String(), missing.Body.String())
	}
	env := func(rec *httptest.ResponseRecorder) httpx.Problem {
		var body struct {
			Error httpx.Problem `json:"error"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode problem envelope: %v", err)
		}
		return body.Error
	}
	if a, b := env(cross), env(missing); a.Code != b.Code || a.Message != strings.ReplaceAll(b.Message, ghost, theirs.BundleObject) {
		t.Errorf("denials differ: %+v vs %+v", a, b)
	}
	for _, leak := range []string{devPhone, appTheirs, "com.example.theirs", "their bundle", "exists", "owner", "app"} {
		if strings.Contains(strings.ToLower(cross.Body.String()), strings.ToLower(leak)) {
			t.Errorf("denial leaks %q: %s", leak, cross.Body.String())
		}
	}

	// Neither device is offered the other's app.
	for _, tc := range []struct {
		device, app string
		want        int
	}{
		{devWatch, appMine, 1},
		{devPhone, appTheirs, 1},
	} {
		payload, err := syncer.Sync(s.ctx, tc.device)
		if err != nil {
			t.Fatalf("sync %s: %v", tc.device, err)
		}
		apps := payload["apps"].([]syncApp)
		if len(apps) != tc.want || apps[0].AppUUID != tc.app {
			t.Fatalf("sync %s apps = %+v, want only %s", tc.device, apps, tc.app)
		}
	}
}

// An object referenced only by an older deployment is refused: not while the
// device is being offered something newer, not after a newer generation went
// healthy, and again once a rollback points the device back at it.
func TestObjectEndpointRefusesOtherGenerations(t *testing.T) {
	s := newDeployStack(t)
	s.devices()
	app := appUUIDs[2]
	insertApp(t, s.db, app, "com.example.generation")

	g1 := s.generation(app, []string{"watchos"}, "gen one", "one")
	g2 := s.generation(app, []string{"watchos"}, "gen two", "two")
	g3 := s.generation(app, []string{"watchos"}, "gen three", "three")
	g4 := s.generation(app, []string{"watchos"}, "gen four never deployed", "four")
	h := objHandler(objSync(s), objDevice(devWatch))

	// Generation 1 goes healthy, then 2 goes healthy: the superseded release is
	// no longer downloadable even though it was once.
	objAckHealthy(t, s, devWatch, app, objDeploy(t, s, devWatch, app, g1.Generation))
	objAckHealthy(t, s, devWatch, app, objDeploy(t, s, devWatch, app, g2.Generation))
	objFetchOK(t, h, g2.BundleObject, "gen two")
	objNotFound(t, h, g1.BundleObject, "superseded healthy generation")

	// Generation 3 is offered but fails: it stays downloadable as the live row,
	// generation 2 as the newest healthy fallback, generation 1 still refused.
	dep3 := objDeploy(t, s, devWatch, app, g3.Generation)
	objAckFailed(t, s, devWatch, app, dep3)
	objFetchOK(t, h, g3.BundleObject, "gen three")
	objFetchOK(t, h, g2.BundleObject, "gen two")
	objNotFound(t, h, g1.BundleObject, "generation older than live and healthy")

	// A generation that was never deployed to this device is refused too.
	objNotFound(t, h, g4.BundleObject, "never-deployed generation")

	// An explicit rollback points the device at generation 1 again, so its
	// objects become downloadable (G-01: a new sequence, an older generation).
	if _, err := s.dep.Rollback(s.ctx, devWatch, app, g1.Generation, "test@smush"); err != nil {
		t.Fatalf("rollback: %v", err)
	}
	objFetchOK(t, h, g1.BundleObject, "gen one")
}

// checkObjectHash mirrors objects.CheckHash; the route-level checks run behind
// the auth checks, so an admin sees INVALID_ARGUMENT while a device only ever
// sees NOT_FOUND (no format oracle through the allow-list).
func TestObjectEndpointRejectsMalformedHashes(t *testing.T) {
	s := newDeployStack(t)
	s.devices()
	app := testAppUUID()
	insertApp(t, s.db, app, "com.example.hashform")
	g := s.generation(app, []string{"watchos"}, "hash form bundle", "a")
	objAckHealthy(t, s, devWatch, app, objDeploy(t, s, devWatch, app, g.Generation))

	syncer := objSync(s)
	admin := objHandler(syncer, objAdmin("dev"))
	bad := []string{
		"not-a-hash",
		"sha256:zzzz",
		"sha256:" + strings.Repeat("A", 64), // uppercase hex is not a content hash
		"sha256:" + strings.Repeat("0", 63), // wrong digest length
		"sha512:" + strings.Repeat("0", 64), // wrong algorithm
		strings.Repeat("0", 71),             // right length, no prefix
		"sha256:" + strings.Repeat("0", 63) + "g",
	}
	for _, hash := range bad {
		rec := objGet(t, admin, hash)
		if rec.Code != http.StatusBadRequest || problemCode(jsonProblem(rec)) != httpx.CodeInvalidArgument {
			t.Errorf("admin GET %q = %d %s, want 400 INVALID_ARGUMENT", hash, rec.Code, rec.Body.String())
		}
		mustField(t, jsonProblem(rec), "hash")
	}

	// The same malformed hash asked by a device answers NOT_FOUND: the allow-list
	// check runs first, so the endpoint never becomes an oracle for hash syntax
	// or for what the store holds.
	dev := objHandler(syncer, objDevice(devWatch))
	for _, hash := range bad {
		objNotFound(t, dev, hash, "malformed hash from a device")
	}
}

// handleSync only answers devices, and what it offers is exactly what the object
// endpoint will then serve: the payload never lists a hash the caller cannot get.
func TestDeviceSyncAndObjectEndpointAgree(t *testing.T) {
	s := newDeployStack(t)
	s.devices()
	app := testAppUUID()
	insertApp(t, s.db, app, "com.example.synckey")
	g := objRichGeneration(t, s, app, "sync offered bundle")
	objAckHealthy(t, s, devWatch, app, objDeploy(t, s, devWatch, app, g.Generation))
	objDeploy(t, s, devPhone, app, g.Generation)

	syncer := objSync(s)
	dev := objHandler(syncer, objDevice(devWatch))
	rec := call(t, dev, http.MethodGet, "/api/v1/device/sync", nil, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("device sync = %d: %s", rec.Code, rec.Body.String())
	}
	var wire struct {
		Apps []struct {
			Objects []struct {
				Hash  string `json:"hash"`
				Bytes int64  `json:"bytes"`
				Kind  string `json:"kind"`
			} `json:"objects"`
		} `json:"apps"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &wire); err != nil {
		t.Fatalf("decode sync payload: %v", err)
	}
	if len(wire.Apps) != 1 || len(wire.Apps[0].Objects) != 3 {
		t.Fatalf("sync payload apps = %+v", wire.Apps)
	}
	for _, o := range wire.Apps[0].Objects {
		objFetchOK(t, dev, o.Hash, map[string]string{
			ObjectKindEntry: "sync offered bundle", ObjectKindAsset: "asset:data", ObjectKindBackend: "backend-wasm-module"}[o.Kind])
	}
	// The source archive is never in the download list, so a device is not told to
	// fetch an object it cannot have (the signed manifest itself still names the
	// hash, which the object endpoint then withholds).
	for _, o := range wire.Apps[0].Objects {
		if o.Hash == g.SourceObject {
			t.Errorf("sync download list offers the source archive: %+v", o)
		}
		if o.Bytes <= 0 {
			t.Errorf("object %s (%s) reported %d bytes", o.Kind, o.Hash, o.Bytes)
		}
	}

	// An admin key on the device endpoint is an unauthenticated caller: it must
	// not learn the device's catalogue either.
	admin := objHandler(syncer, objAdmin("dev"))
	rec = call(t, admin, http.MethodGet, "/api/v1/device/sync", nil, "")
	if rec.Code != http.StatusUnauthorized || problemCode(jsonProblem(rec)) != httpx.CodeUnauthenticated {
		t.Errorf("admin on /device/sync: %d %s, want 401 UNAUTHENTICATED", rec.Code, rec.Body.String())
	}
}

// A deployment row pointing at a generation that cannot be read (deleted, or
// written by another workstream) must withhold that generation's objects and
// still serve the rest of the device's allow-list, with a warning in the log.
func TestObjectEndpointSkipsUnreadableGeneration(t *testing.T) {
	s := newDeployStack(t)
	s.devices()
	app := testAppUUID()
	insertApp(t, s.db, app, "com.example.unreadable")
	good := s.generation(app, []string{"watchos"}, "readable bundle", "ok")
	objAckHealthy(t, s, devWatch, app, objDeploy(t, s, devWatch, app, good.Generation))
	broken := s.generation(app, []string{"watchos"}, "broken bundle", "bad")
	objDeploy(t, s, devWatch, app, broken.Generation)

	if _, err := s.db.Exec(`DELETE FROM generations WHERE app_id = ? AND generation = ?`, app, broken.Generation); err != nil {
		t.Fatalf("delete generation: %v", err)
	}

	var logBuf bytes.Buffer
	syncer := objSync(s)
	syncer.Log(slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelWarn})))
	h := objHandler(syncer, objDevice(devWatch))

	objNotFound(t, h, broken.BundleObject, "object of an unreadable generation")
	objFetchOK(t, h, good.BundleObject, "readable bundle") // still served, no 500
	if !strings.Contains(logBuf.String(), "undeployable generation") {
		t.Errorf("expected an 'undeployable generation' warning, got %s", logBuf.String())
	}
}

// --- PreviousHealthy -------------------------------------------------------

// PreviousHealthy returns the newest deployment this device acked healthy: not a
// newer row that never reached healthy, not a rollback that is still queued, and
// never another device's row.
func TestPreviousHealthyPicksTheNewestHealthyRow(t *testing.T) {
	s := newDeployStack(t)
	s.devices()
	app := testAppUUID()
	insertApp(t, s.db, app, "com.example.prevhealthy")

	dep1 := objDeploy(t, s, devWatch, app, s.generation(app, []string{"watchos"}, "ph one", "1").Generation)
	objAckHealthy(t, s, devWatch, app, dep1)
	dep2 := objDeploy(t, s, devWatch, app, s.generation(app, []string{"watchos"}, "ph two", "2").Generation)
	objAckFailed(t, s, devWatch, app, dep2)
	dep3 := objDeploy(t, s, devWatch, app, s.generation(app, []string{"watchos"}, "ph three", "3").Generation)
	objAckHealthy(t, s, devWatch, app, dep3)

	got, err := s.dep.PreviousHealthy(s.ctx, devWatch, app)
	if err != nil {
		t.Fatalf("PreviousHealthy: %v", err)
	}
	if got.Sequence != dep3.Sequence || got.DesiredGeneration != 3 || got.Status != DeployHealthy {
		t.Fatalf("PreviousHealthy = %+v, want the gen 3 row (sequence %d)", got, dep3.Sequence)
	}

	// Losing the healthy flag on the newest row moves the answer back to the older
	// healthy one: sequence 3 reports a local fallback, so only sequence 1 counts
	// (never sequence 2, which failed).
	if err := s.ackSeq(devWatch, app, dep3.Sequence, DeployRolledBack, nil, "fell back locally"); err != nil {
		t.Fatalf("rolled_back ack: %v", err)
	}
	got, err = s.dep.PreviousHealthy(s.ctx, devWatch, app)
	if err != nil {
		t.Fatalf("PreviousHealthy after rollback ack: %v", err)
	}
	if got.Sequence != dep1.Sequence || got.DesiredGeneration != 1 {
		t.Fatalf("PreviousHealthy = %+v, want the gen 1 row", got)
	}

	// A newer queued row does not displace that answer either.
	dep4 := objDeploy(t, s, devWatch, app, s.generation(app, []string{"watchos"}, "ph four", "4").Generation)
	got, err = s.dep.PreviousHealthy(s.ctx, devWatch, app)
	if err != nil {
		t.Fatalf("PreviousHealthy with live queue: %v", err)
	}
	if got.Sequence != dep1.Sequence {
		t.Fatalf("PreviousHealthy = %+v while sequence %d is live, want sequence %d", got, dep4.Sequence, dep1.Sequence)
	}

	// A device/app pair looks up its own rows only.
	phoneDep := objDeploy(t, s, devPhone, app, s.generation(app, []string{"watchos", "ios"}, "ph phone", "p").Generation)
	objAckHealthy(t, s, devPhone, app, phoneDep)
	phonePrev, phoneErr := s.dep.PreviousHealthy(s.ctx, devPhone, app)
	if phoneErr != nil {
		t.Fatalf("phone PreviousHealthy: %v", phoneErr)
	}
	if phonePrev.Sequence != phoneDep.Sequence || phonePrev.DeviceID != devPhone {
		t.Fatalf("phone PreviousHealthy = %+v, want its own sequence %d", phonePrev, phoneDep.Sequence)
	}
	if watchPrev, prevErr := s.dep.PreviousHealthy(s.ctx, devWatch, app); prevErr != nil || watchPrev.DeviceID != devWatch || watchPrev.Sequence != dep1.Sequence {
		t.Fatalf("watch PreviousHealthy changed after the phone went healthy: %+v %v", watchPrev, prevErr)
	}
	// A device that never reported healthy has no previous release.
	if _, err := s.dep.PreviousHealthy(s.ctx, devSecond, app); problemCode(err) != httpx.CodeNotFound {
		t.Errorf("PreviousHealthy with no healthy row = %v, want NOT_FOUND", err)
	}
	// Unknown app and unknown device also answer NOT_FOUND rather than 200.
	if _, err := s.dep.PreviousHealthy(s.ctx, devWatch, "com.example.nothere"); problemCode(err) != httpx.CodeNotFound {
		t.Errorf("PreviousHealthy unknown app = %v, want NOT_FOUND", err)
	}
	if _, err := s.dep.PreviousHealthy(s.ctx, "no-such-device", app); problemCode(err) != httpx.CodeNotFound {
		t.Errorf("PreviousHealthy unknown device = %v, want NOT_FOUND", err)
	}
}
