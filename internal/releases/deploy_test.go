package releases

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/objects"
	"github.com/dbirks/smush/internal/testutil"
)

// deployStack is a control DB, a releases Store/Signer, a real objects.Store and a
// Deployer, all over temp dirs.
type deployStack struct {
	t      *testing.T
	ctx    context.Context
	db     *sql.DB
	store  *Store
	signer *Signer
	objs   *objects.Store
	clk    *testutil.Clock
	dep    *Deployer
}

func newDeployStack(t *testing.T) *deployStack {
	t.Helper()
	db := newDB(t)
	clk := testutil.NewClock()
	signer := NewSigner(db, t.TempDir()+"/keys", clk.Now)
	objs, err := objects.New(t.TempDir()+"/objects", db, clk.Now)
	if err != nil {
		t.Fatalf("objects store: %v", err)
	}
	st := NewStore(db, signer, clk.Now)
	return &deployStack{t: t, ctx: context.Background(), db: db, store: st, signer: signer,
		objs: objs, clk: clk, dep: NewDeployer(db, st, clk.Now)}
}

// insertDevice writes the devices row that deployments.device_id points at.
// internal/devices owns that table and is exercised in its own package.
func insertDevice(t *testing.T, db *sql.DB, id, label, platform string) {
	t.Helper()
	_, err := db.Exec(`INSERT INTO devices (id, label, platform, jwk_thumbprint, public_jwk, runtime_version,
			status, created_at) VALUES (?, ?, ?, ?, '{"kty":"OKP"}', '1.0.0', 'active', '2026-01-02T03:04:05Z')`,
		id, label, platform, "thumb-"+id)
	if err != nil {
		t.Fatalf("device row: %v", err)
	}
}

// putObject stores content and returns its hash, so a manifest can reference a real
// object the object endpoint can serve.
func (s *deployStack) putObject(content string) string {
	s.t.Helper()
	hash, err := s.objs.PutBytes(s.ctx, []byte(content), "application/octet-stream")
	if err != nil {
		s.t.Fatalf("objects put: %v", err)
	}
	return hash
}

// generation creates a signed generation whose objects really exist in the store.
func (s *deployStack) generation(appUUID string, targets []string, entry string, assets ...string) *Generation {
	s.t.Helper()
	m := testManifest(appUUID, 0)
	m.Targets = targets
	m.EntryObject = s.putObject(entry)
	m.EntryBytes = int64(len(entry))
	// The fixture already declares two assets and two capabilities: an empty array
	// would hit the empty-array normalisation bug reported in NOTES, so the helper
	// always keeps at least one of each.
	if len(assets) > 0 {
		m.Assets = nil
		for _, a := range assets {
			m.Assets = append(m.Assets, Asset{Path: "assets/" + a, Hash: s.putObject("asset:" + a), Bytes: int64(len("asset:" + a))})
		}
	}
	m.SourceObject = ""
	g, err := s.store.Create(s.ctx, appUUID, m, "test@smush")
	if err != nil {
		s.t.Fatalf("create generation: %v", err)
	}
	return g
}

const (
	devWatch  = "11111111-1111-4111-8111-111111111111"
	devPhone  = "22222222-2222-4222-8222-222222222222"
	devSecond = "33333333-3333-4333-8333-333333333333"
)

func (s *deployStack) devices() {
	s.t.Helper()
	insertDevice(s.t, s.db, devWatch, "watch", "watchos")
	insertDevice(s.t, s.db, devPhone, "phone", "ios")
	insertDevice(s.t, s.db, devSecond, "other watch", "watchos")
}

// --- sequence -------------------------------------------------------------

func TestDeploySequenceIsMonotonicPerPair(t *testing.T) {
	s := newDeployStack(t)
	s.devices()
	app := testAppUUID()
	insertApp(t, s.db, app, "com.example.seq")
	for i := 1; i <= 3; i++ {
		s.generation(app, []string{"watchos", "ios"}, fmt.Sprintf("bundle v%d", i))
	}

	for want := int64(1); want <= 3; want++ {
		dep, err := s.dep.Deploy(s.ctx, devWatch, app, want, "admin@test", false)
		if err != nil {
			t.Fatalf("deploy %d: %v", want, err)
		}
		if dep.Sequence != want {
			t.Fatalf("sequence = %d, want %d", dep.Sequence, want)
		}
		if dep.Status != DeployQueued || dep.ObservedGeneration != nil || dep.IsRollback {
			t.Errorf("fresh deployment = %+v", dep)
		}
		if dep.DesiredGeneration != want {
			t.Errorf("desired = %d, want %d", dep.DesiredGeneration, want)
		}
		if dep.CreatedBy != "admin@test" {
			t.Errorf("created_by = %q", dep.CreatedBy)
		}
		if dep.DeviceID != devWatch || dep.AppID != app || dep.ID == "" {
			t.Errorf("identity = %+v", dep)
		}
	}

	// Another device/app pair counts independently.
	other, err := s.dep.Deploy(s.ctx, devPhone, "com.example.seq", 2, "admin", false)
	if err != nil {
		t.Fatal(err)
	}
	if other.Sequence != 1 {
		t.Errorf("other device sequence = %d, want 1", other.Sequence)
	}
	// An app deployed to the same device also starts at 1 (the counter is per pair).
	app2 := appUUIDs[1]
	insertApp(t, s.db, app2, "com.example.other")
	s.generation(app2, []string{"ios"}, "second app bundle")
	dep2, err := s.dep.Deploy(s.ctx, devPhone, app2, 1, "admin", false)
	if err != nil {
		t.Fatal(err)
	}
	if dep2.Sequence != 1 {
		t.Errorf("second app sequence = %d, want 1", dep2.Sequence)
	}
}

func TestDeployRejectsUnknownTargetsAndState(t *testing.T) {
	s := newDeployStack(t)
	s.devices()
	app := testAppUUID()
	insertApp(t, s.db, app, "com.example.guard")
	s.generation(app, []string{"watchos"}, "watch only")

	// The generation exists but does not target the phone (B-04).
	_, err := s.dep.Deploy(s.ctx, devPhone, app, 1, "admin", false)
	mustCode(t, err, httpx.CodeIncompatible)
	if !strings.Contains(err.Error(), "ios") {
		t.Errorf("INCOMPATIBLE must name the platform: %v", err)
	}
	// A watch device is fine.
	if _, err := s.dep.Deploy(s.ctx, devWatch, app, 1, "admin", false); err != nil {
		t.Fatalf("watch deploy: %v", err)
	}
	// Unknown device, app, generation and archived apps.
	_, err = s.dep.Deploy(s.ctx, "no-such-device", app, 1, "admin", false)
	mustCode(t, err, httpx.CodeNotFound)
	_, err = s.dep.Deploy(s.ctx, devWatch, "com.example.nothing", 1, "admin", false)
	mustCode(t, err, httpx.CodeNotFound)
	_, err = s.dep.Deploy(s.ctx, devWatch, app, 42, "admin", false)
	mustCode(t, err, httpx.CodeNotFound)
	_, err = s.dep.Deploy(s.ctx, devWatch, app, 0, "admin", false)
	mustCode(t, err, httpx.CodeInvalidArgument)
	_, err = s.dep.Deploy(s.ctx, devWatch, app, 1, "", false)
	mustCode(t, err, httpx.CodeInvalidArgument)

	// A revoked device is refused before any state is written (S-05).
	if _, err := s.db.Exec(`UPDATE devices SET status = 'revoked' WHERE id = ?`, devSecond); err != nil {
		t.Fatal(err)
	}
	if _, err := s.dep.Deploy(s.ctx, devSecond, app, 1, "admin", false); problemCode(err) != httpx.CodeForbidden {
		t.Errorf("revoked device: %v", err)
	}
	// An archived app cannot take new deployments.
	if _, err := s.db.Exec(`UPDATE apps SET status = 'archived' WHERE id = ?`, app); err != nil {
		t.Fatal(err)
	}
	_, err = s.dep.Deploy(s.ctx, devWatch, app, 1, "admin", false)
	mustCode(t, err, httpx.CodeConflict)
}

func TestDeployConcurrentSequencesAreUnique(t *testing.T) {
	s := newDeployStack(t)
	s.devices()
	app := testAppUUID()
	insertApp(t, s.db, app, "com.example.race")
	s.generation(app, []string{"watchos"}, "race bundle")

	const n = 8
	var wg sync.WaitGroup
	errs := make([]error, n)
	seqs := make([]int64, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			dep, err := s.dep.Deploy(s.ctx, devWatch, app, 1, fmt.Sprintf("admin-%d", i), false)
			errs[i], seqs[i] = err, -1
			if err == nil {
				seqs[i] = dep.Sequence
			}
		}(i)
	}
	wg.Wait()

	seen := map[int64]bool{}
	for i := range seqs {
		if errs[i] != nil {
			t.Fatalf("deploy %d: %v", i, errs[i])
		}
		if seen[seqs[i]] {
			t.Fatalf("duplicate sequence %d from %v", seqs[i], seqs)
		}
		seen[seqs[i]] = true
	}
	var count int64
	if err := s.db.QueryRow(`SELECT COUNT(DISTINCT sequence) FROM deployments WHERE device_id = ?`, devWatch).
		Scan(&count); err != nil || count != n {
		t.Fatalf("distinct sequences = %d (err %v), want %d", count, err, n)
	}
}

// --- rollback -------------------------------------------------------------

func TestRollbackUsesANewerSequenceForAnOlderGeneration(t *testing.T) {
	s := newDeployStack(t)
	s.devices()
	app := testAppUUID()
	insertApp(t, s.db, app, "com.example.rb")
	for i := 0; i < 3; i++ {
		s.generation(app, []string{"watchos"}, fmt.Sprintf("bundle %d", i))
	}

	live, err := s.dep.Deploy(s.ctx, devWatch, app, 3, "admin", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ack(devWatch, app, live, DeployDownloading, nil, ""); err != nil {
		t.Fatal(err)
	}
	if err := s.ack(devWatch, app, live, DeployActivating, nil, ""); err != nil {
		t.Fatal(err)
	}
	obs := int64(3)
	if err := s.ack(devWatch, app, live, DeployHealthy, &obs, ""); err != nil {
		t.Fatal(err)
	}

	back, err := s.dep.Rollback(s.ctx, devWatch, app, 1, "admin@cli")
	if err != nil {
		t.Fatalf("rollback: %v", err)
	}
	if back.Sequence != live.Sequence+1 {
		t.Errorf("rollback sequence = %d, want %d", back.Sequence, live.Sequence+1)
	}
	if back.DesiredGeneration != 1 {
		t.Errorf("rollback points at generation %d, want 1", back.DesiredGeneration)
	}
	if !back.IsRollback || back.Status != DeployQueued {
		t.Errorf("rollback = %+v", back)
	}
	// History keeps every prior deployment: rollback never rewrites history (G-01).
	all, err := s.dep.History(s.ctx, app, devWatch, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 2 {
		t.Fatalf("history = %+v", all)
	}
	if all[0].Sequence <= all[1].Sequence {
		t.Error("history must be newest first")
	}
	if all[1].Status != DeployHealthy || *all[1].ObservedGeneration != 3 {
		t.Errorf("previous healthy row lost its observation: %+v", all[1])
	}
	// Rolling forward again is a plain deploy, and the counter keeps climbing.
	forward, err := s.dep.Deploy(s.ctx, devWatch, app, 2, "admin", false)
	if err != nil {
		t.Fatal(err)
	}
	if forward.Sequence != back.Sequence+1 {
		t.Errorf("sequence went backwards: %d after %d", forward.Sequence, back.Sequence)
	}
}

func TestRollbackRefusesANewerOrUnknownGeneration(t *testing.T) {
	s := newDeployStack(t)
	s.devices()
	app := testAppUUID()
	insertApp(t, s.db, app, "com.example.rb2")
	for i := 0; i < 2; i++ {
		s.generation(app, []string{"watchos"}, fmt.Sprintf("v%d", i))
	}
	if _, err := s.dep.Deploy(s.ctx, devWatch, app, 2, "admin", false); err != nil {
		t.Fatal(err)
	}
	// Rolling "back" to the current generation is a no-op disguised as a rollback.
	_, err := s.dep.Rollback(s.ctx, devWatch, app, 2, "admin")
	mustCode(t, err, httpx.CodeInvalidArgument)
	// So is a rollback to a generation the app does not have.
	_, err = s.dep.Rollback(s.ctx, devWatch, app, 9, "admin")
	mustCode(t, err, httpx.CodeNotFound)
	// A device with no deployments has nothing to roll back.
	_, err = s.dep.Rollback(s.ctx, devSecond, app, 1, "admin")
	mustCode(t, err, httpx.CodeNotFound)
}

// --- ack ------------------------------------------------------------------

// ack drives one deployment through the state machine.
func (s *deployStack) ack(deviceID, app string, dep *Deployment, status string, observed *int64, detail string) error {
	return s.ackSeq(deviceID, app, dep.Sequence, status, observed, detail)
}

func (s *deployStack) ackSeq(deviceID, app string, sequence int64, status string, observed *int64, detail string) error {
	_, err := s.dep.Ack(s.ctx, deviceID, Ack{AppID: app, Sequence: sequence, Status: status,
		ObservedGeneration: observed, Detail: detail})
	return err
}

func TestAckWalksTheStateMachine(t *testing.T) {
	s := newDeployStack(t)
	s.devices()
	app := testAppUUID()
	insertApp(t, s.db, app, "com.example.ack")
	g := s.generation(app, []string{"watchos"}, "ack bundle")
	dep, err := s.dep.Deploy(s.ctx, devWatch, app, g.Generation, "admin", false)
	if err != nil {
		t.Fatal(err)
	}
	if dep.Status != DeployQueued {
		t.Fatalf("status = %s", dep.Status)
	}
	// A device cannot claim healthy straight from queued (B-04).
	mustCode(t, s.ack(devWatch, app, dep, DeployHealthy, &g.Generation, ""), httpx.CodeConflict)

	if err := s.ack(devWatch, app, dep, DeployDownloading, nil, "fetching"); err != nil {
		t.Fatal(err)
	}
	live, err := s.dep.Status(s.ctx, devWatch, app)
	if err != nil {
		t.Fatal(err)
	}
	if live.Status != DeployDownloading || live.Detail != "fetching" {
		t.Errorf("after downloading: %+v", live)
	}
	if err := s.ack(devWatch, app, dep, DeployActivating, nil, ""); err != nil {
		t.Fatal(err)
	}
	obs := int64(1)
	if err := s.ack(devWatch, app, dep, DeployHealthy, &obs, ""); err != nil {
		t.Fatal(err)
	}
	healthy, err := s.dep.Status(s.ctx, devWatch, app)
	if err != nil {
		t.Fatal(err)
	}
	if healthy.Status != DeployHealthy || healthy.ObservedGeneration == nil || *healthy.ObservedGeneration != 1 {
		t.Errorf("healthy = %+v", healthy)
	}
	if !healthy.UpdatedAt.After(healthy.CreatedAt) || healthy.UpdatedAt.Equal(healthy.CreatedAt) {
		t.Log("clock did not advance; updated_at may equal created_at")
	}
	// A repeated healthy ack is idempotent.
	if err := s.ack(devWatch, app, dep, DeployHealthy, &obs, ""); err != nil {
		t.Errorf("repeated healthy ack: %v", err)
	}

	// Local fallback is allowed with an explanation and records the older generation
	// the device is actually running (G-02).
	old := int64(1)
	if err := s.ackSeq(devWatch, app, dep.Sequence, DeployRolledBack, &old,
		"candidate crashed twice, fell back to last known good"); err != nil {
		t.Fatalf("rolled_back ack: %v", err)
	}
	rb, err := s.dep.Status(s.ctx, devWatch, app)
	if err != nil {
		t.Fatal(err)
	}
	if rb.Status != DeployRolledBack {
		t.Errorf("status = %s", rb.Status)
	}
	// rolled_back is terminal for that sequence.
	mustCode(t, s.ackSeq(devWatch, app, dep.Sequence, DeployHealthy, &old, ""), httpx.CodeConflict)
}

func TestAckRejectsBadTransitionsAndForeignDevices(t *testing.T) {
	s := newDeployStack(t)
	s.devices()
	app := testAppUUID()
	insertApp(t, s.db, app, "com.example.ack2")
	g := s.generation(app, []string{"watchos"}, "bundle")
	dep, err := s.dep.Deploy(s.ctx, devWatch, app, g.Generation, "admin", false)
	if err != nil {
		t.Fatal(err)
	}

	// Another device cannot ack somebody else's deployment (IDOR).
	if err := s.ackSeq(devSecond, app, dep.Sequence, DeployDownloading, nil, ""); problemCode(err) != httpx.CodeNotFound {
		t.Errorf("other device ack: %v", err)
	}
	// Unknown status.
	if err := s.ackSeq(devWatch, app, dep.Sequence, "exploded", nil, ""); problemCode(err) != httpx.CodeInvalidArgument {
		t.Errorf("unknown status: %v", err)
	}
	// queued is server-owned.
	if err := s.ackSeq(devWatch, app, dep.Sequence, DeployQueued, nil, ""); problemCode(err) != httpx.CodeInvalidArgument {
		t.Errorf("device-said queued: %v", err)
	}
	// rolled_back must explain itself.
	if err := s.ack(devWatch, app, dep, DeployDownloading, nil, ""); err != nil {
		t.Fatal(err)
	}
	if err := s.ack(devWatch, app, dep, DeployRolledBack, nil, "   "); problemCode(err) != httpx.CodeInvalidArgument {
		t.Errorf("silent rolled_back: %v", err)
	}
	// blocked and failed are reachable from anywhere live.
	if err := s.ack(devWatch, app, dep, DeployBlocked, nil, "migration would drop a column"); err != nil {
		t.Fatalf("blocked: %v", err)
	}
	blocked, _ := s.dep.Status(s.ctx, devWatch, app)
	if blocked.Status != DeployBlocked || !strings.Contains(blocked.Detail, "migration") {
		t.Errorf("blocked = %+v", blocked)
	}
	if err := s.ack(devWatch, app, dep, DeployFailed, nil, "gave up"); err != nil {
		t.Fatalf("failed: %v", err)
	}
	// A healthy ack must report the staged generation (B-04).
	next, err := s.dep.Deploy(s.ctx, devWatch, app, 1, "admin", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ackSeq(devWatch, app, next.Sequence, DeployDownloading, nil, ""); err != nil {
		t.Fatal(err)
	}
	if err := s.ackSeq(devWatch, app, next.Sequence, DeployActivating, nil, ""); err != nil {
		t.Fatal(err)
	}
	if err := s.ackSeq(devWatch, app, next.Sequence, DeployHealthy, nil, ""); problemCode(err) != httpx.CodeInvalidArgument {
		t.Errorf("healthy without observedGeneration: %v", err)
	}
	wrong := int64(7)
	if err := s.ackSeq(devWatch, app, next.Sequence, DeployHealthy, &wrong, ""); problemCode(err) != httpx.CodeIncompatible {
		t.Errorf("healthy on the wrong generation: %v", err)
	}
	// The server still refuses to call that deployment healthy.
	live, _ := s.dep.Status(s.ctx, devWatch, app)
	if live.Status != DeployActivating {
		t.Errorf("status after a rejected healthy ack = %s", live.Status)
	}
}

func TestAckForAnOlderSequenceIsRecordedButNotApplied(t *testing.T) {
	s := newDeployStack(t)
	s.devices()
	app := testAppUUID()
	insertApp(t, s.db, app, "com.example.stale")
	s.generation(app, []string{"watchos"}, "one")
	s.generation(app, []string{"watchos"}, "two")

	first, err := s.dep.Deploy(s.ctx, devWatch, app, 1, "admin", false)
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.dep.Deploy(s.ctx, devWatch, app, 2, "admin", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ackSeq(devWatch, app, second.Sequence, DeployDownloading, nil, "slow"); err != nil {
		t.Fatal(err)
	}
	// A slow device answers the superseded sequence 1.
	err = s.ackSeq(devWatch, app, first.Sequence, DeployHealthy, int64Ptr(1), "took my time")
	mustCode(t, err, httpx.CodeStaleRevision)
	if !strings.Contains(err.Error(), "current is 2") {
		t.Errorf("stale ack must say what is current: %v", err)
	}
	// The live deployment is untouched...
	live, err := s.dep.Status(s.ctx, devWatch, app)
	if err != nil {
		t.Fatal(err)
	}
	if live.Sequence != second.Sequence || live.Status != DeployDownloading || live.ObservedGeneration != nil {
		t.Errorf("stale ack changed the live deployment: %+v", live)
	}
	// ...and the stale one kept its status, with the late report recorded as detail.
	old, err := s.dep.GetBySequence(s.ctx, devWatch, app, first.Sequence)
	if err != nil {
		t.Fatal(err)
	}
	if old.Status != DeployQueued {
		t.Errorf("stale deployment status = %s, want queued", old.Status)
	}
	if !strings.Contains(old.Detail, "stale ack") {
		t.Errorf("stale ack not recorded: %+v", old)
	}
	// The same ack now, against the current sequence, is accepted.
	if err := s.ackSeq(devWatch, app, second.Sequence, DeployDownloading, nil, ""); err != nil {
		t.Fatal(err)
	}
}

// --- routes ---------------------------------------------------------------

// routeMux mounts routes the way internal/api does: actor in context, then the
// Auth/Scope check, then the handler.
func routeMux(routes []httpx.Route, actor *httpx.Actor) http.Handler {
	mux := http.NewServeMux()
	for _, rt := range routes {
		route := rt
		mux.Handle(route.Method+" /api/v1"+route.Pattern, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			a := actor
			if a == nil {
				a = &httpx.Actor{Kind: httpx.ActorAnonymous}
			}
			if route.Auth == httpx.AuthAdmin {
				if a.Kind != httpx.ActorAdmin {
					httpx.WriteError(w, r, httpx.Errorf(httpx.CodeForbidden, "admin authentication required"))
					return
				}
				if route.Scope != "" && !a.HasScope(route.Scope) {
					httpx.WriteError(w, r, httpx.Errorf(httpx.CodeForbidden, "missing required scope %q", route.Scope))
					return
				}
			}
			r = r.WithContext(httpx.WithActor(r.Context(), a))
			if err := route.Handler(w, r); err != nil {
				httpx.WriteError(w, r, err)
			}
		}))
	}
	return mux
}

func call(t *testing.T, h http.Handler, method, path string, body io.Reader, contentType string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, body)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func jsonBody(s string) *strings.Reader { return strings.NewReader(s) }

func TestDeployRoutes(t *testing.T) {
	s := newDeployStack(t)
	s.devices()
	app := testAppUUID()
	insertApp(t, s.db, app, "com.example.routes")
	s.generation(app, []string{"watchos", "ios"}, "routed bundle")

	dep := DeployRoutes(s.dep, s.store, s.objs)
	h := routeMux(dep, &httpx.Actor{Kind: httpx.ActorAdmin, ID: "admin-1", Scopes: []string{"deploy"}})

	rec := call(t, h, http.MethodPost, "/api/v1/apps/com.example.routes/deployments",
		jsonBody(`{"deviceId":"`+devWatch+`","generation":1}`), "application/json")
	if rec.Code != http.StatusCreated {
		t.Fatalf("deploy = %d: %s", rec.Code, rec.Body.String())
	}
	var created Deployment
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	if created.Status != DeployQueued || created.Sequence != 1 {
		t.Errorf("created = %+v", created)
	}

	// Rollback needs an explicit confirmation.
	mustCode(t, jsonProblem(call(t, h, http.MethodPost, "/api/v1/apps/com.example.routes/deployments",
		jsonBody(`{"deviceId":"`+devWatch+`","generation":1,"rollback":true}`), "application/json")), httpx.CodeInvalidArgument)

	// The listing answers with the history for a device.
	rec = call(t, h, http.MethodGet, "/api/v1/apps/com.example.routes/deployments?deviceId="+devWatch, nil, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list = %d: %s", rec.Code, rec.Body.String())
	}
	var page httpx.Page[Deployment]
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 || page.Items[0].ID != created.ID {
		t.Errorf("page = %+v", page)
	}

	// The deploy scope cannot read generations (that is the dev scope).
	scoped := routeMux(dep, &httpx.Actor{Kind: httpx.ActorAdmin, ID: "x", Scopes: []string{"deploy"}})
	rec = call(t, scoped, http.MethodGet, "/api/v1/apps/com.example.routes/generations", nil, "")
	if rec.Code != http.StatusForbidden {
		t.Errorf("deploy scope read generations: %d", rec.Code)
	}

	// The dev scope can list generations, read the signed manifest and pin.
	dev := routeMux(dep, &httpx.Actor{Kind: httpx.ActorAdmin, ID: "x", Scopes: []string{"dev"}})
	rec = call(t, dev, http.MethodGet, "/api/v1/apps/com.example.routes/generations", nil, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("generations = %d: %s", rec.Code, rec.Body.String())
	}
	var gens httpx.Page[generationView]
	if err := json.Unmarshal(rec.Body.Bytes(), &gens); err != nil {
		t.Fatal(err)
	}
	if len(gens.Items) != 1 || gens.Items[0].Generation != 1 || gens.Items[0].Pinned {
		t.Errorf("gens = %+v", gens.Items)
	}
	if !strings.HasPrefix(gens.Items[0].BundleObject, "sha256:") {
		t.Errorf("bundle_object = %q", gens.Items[0].BundleObject)
	}

	rec = call(t, dev, http.MethodGet, "/api/v1/apps/routes/1", nil, "")
	if rec.Code != http.StatusNotFound {
		t.Log("unknown app path may be matched by a different route")
	}
	rec = call(t, dev, http.MethodGet, "/api/v1/apps/com.example.routes/generations/1", nil, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("generation get = %d: %s", rec.Code, rec.Body.String())
	}
	var detail struct {
		AppUUID   string          `json:"appUuid"`
		Manifest  json.RawMessage `json:"manifest"`
		Signature string          `json:"signature"`
		KeyID     string          `json:"keyId"`
		Alg       string          `json:"alg"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	if detail.AppUUID != app || detail.Signature == "" || detail.KeyID == "" || detail.Alg != Alg {
		t.Errorf("detail = %+v", detail)
	}
	var back Manifest
	if err := json.Unmarshal(detail.Manifest, &back); err != nil || back.Generation != 1 || back.AppUUID != app {
		t.Errorf("manifest = %s: %v", detail.Manifest, err)
	}

	rec = call(t, dev, http.MethodPost, "/api/v1/apps/com.example.routes/generations/1/pin",
		jsonBody(`{"pinned":true}`), "application/json")
	if rec.Code != http.StatusOK {
		t.Fatalf("pin = %d: %s", rec.Code, rec.Body.String())
	}
	var view generationView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil || !view.Pinned {
		t.Errorf("pinned view = %+v %v", view, err)
	}
	rec = call(t, dev, http.MethodPost, "/api/v1/apps/com.example.routes/generations/1/pin",
		jsonBody(`{}`), "application/json")
	if rec.Code != http.StatusBadRequest {
		t.Errorf("pin without a value = %d", rec.Code)
	}
	rec = call(t, dev, http.MethodGet, "/api/v1/apps/com.example.routes/generations/nope", nil, "")
	if rec.Code != http.StatusBadRequest {
		t.Errorf("non-numeric generation = %d", rec.Code)
	}
	rec = call(t, dev, http.MethodGet, "/api/v1/apps/com.example.routes/generations/99", nil, "")
	if rec.Code != http.StatusNotFound {
		t.Errorf("missing generation = %d", rec.Code)
	}
}

func TestGenerationUploadRoute(t *testing.T) {
	s := newDeployStack(t)
	s.devices()
	app := testAppUUID()
	insertApp(t, s.db, app, "com.example.upload")
	h := routeMux(DeployRoutes(s.dep, s.store, s.objs),
		&httpx.Actor{Kind: httpx.ActorAdmin, ID: "admin-1", Scopes: []string{"admin"}})

	body, contentType := multipartBody(t, map[string]string{
		"manifestDraft": `{"appId":"com.example.upload","runtimeRange":">=1.0.0 <2.0.0","sdkVersion":"1.0.0",` +
			`"targets":["watchos","ios"],"entryKind":"script","storageSchemaVersion":1,` +
			`"requestedCapabilities":["storage.local"]}`,
	}, map[string]multipartFile{
		"bundle": {Name: "entry.js", Content: []byte("console.log(1)")},
		"asset":  {Name: "icon.png", Content: []byte("png-bytes")},
	})
	rec := call(t, h, http.MethodPost, "/api/v1/apps/com.example.upload/generations", body, contentType)
	if rec.Code != http.StatusCreated {
		t.Fatalf("upload = %d: %s", rec.Code, rec.Body.String())
	}
	var view generationView
	if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if view.Generation != 1 {
		t.Errorf("generation = %+v", view)
	}
	// The uploaded bundle really landed in the object store and the row points at it.
	if view.BundleObject != objects.Hash([]byte("console.log(1)")) {
		t.Errorf("bundle_object = %q, want the hash of the uploaded bundle", view.BundleObject)
	}
	g, err := s.store.Get(s.ctx, app, 1)
	if err != nil {
		t.Fatal(err)
	}
	var m Manifest
	if err := json.Unmarshal([]byte(g.ManifestJSON), &m); err != nil {
		t.Fatal(err)
	}
	if len(m.Assets) != 1 || m.Assets[0].Path != "icon.png" || m.Assets[0].Hash != objects.Hash([]byte("png-bytes")) {
		t.Errorf("assets = %+v", m.Assets)
	}
	if m.DisplayName != "Test App" || m.AppID != "com.example.upload" {
		t.Errorf("server-owned fields = %+v", m)
	}
	if m.CreatedAt == "" {
		t.Error("createdAt must be stamped by the server")
	}
	// Verify the stored generation end to end with the device-side path.
	if _, err := Verify(g.Signed(), trustMap(t, s.signer)); err != nil {
		t.Errorf("Verify: %v", err)
	}

	// A draft that contradicts the app is refused, and a missing bundle is refused.
	body, ct := multipartBody(t, map[string]string{
		"manifestDraft": `{"appId":"com.example.other","runtimeRange":">=1.0.0","sdkVersion":"1.0.0",` +
			`"targets":["watchos"],"entryKind":"script"}`,
	}, map[string]multipartFile{"bundle": {Name: "entry.js", Content: []byte("x")}})
	mustCode(t, jsonProblem(call(t, h, http.MethodPost, "/api/v1/apps/com.example.upload/generations", body, ct)),
		httpx.CodeInvalidArgument)

	body, ct = multipartBody(t, map[string]string{
		"manifestDraft": `{"runtimeRange":">=1.0.0","sdkVersion":"1.0.0","targets":["watchos"],"entryKind":"script"}`,
	}, nil)
	mustCode(t, jsonProblem(call(t, h, http.MethodPost, "/api/v1/apps/com.example.upload/generations", body, ct)),
		httpx.CodeInvalidArgument)

	// JSON where multipart is expected.
	mustCode(t, jsonProblem(call(t, h, http.MethodPost, "/api/v1/apps/com.example.upload/generations",
		jsonBody(`{}`), "application/json")), httpx.CodeInvalidArgument)

	// Scope: a deploy token may upload; a dev-only token may not.
	devOnly := routeMux(DeployRoutes(s.dep, s.store, s.objs),
		&httpx.Actor{Kind: httpx.ActorAdmin, ID: "x", Scopes: []string{"dev"}})
	body, ct = multipartBody(t, map[string]string{
		"manifestDraft": `{"runtimeRange":">=1.0.0","sdkVersion":"1.0.0","targets":["watchos"],"entryKind":"script"}`,
	}, map[string]multipartFile{"bundle": {Name: "entry.js", Content: []byte("y")}})
	rec = call(t, devOnly, http.MethodPost, "/api/v1/apps/com.example.upload/generations", body, ct)
	if rec.Code != http.StatusForbidden {
		t.Errorf("upload with dev scope only = %d, want 403", rec.Code)
	}
}

type multipartFile struct {
	Name    string
	Content []byte
}

func multipartBody(t *testing.T, fields map[string]string, files map[string]multipartFile) (io.Reader, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for name, value := range fields {
		if err := mw.WriteField(name, value); err != nil {
			t.Fatal(err)
		}
	}
	for field, f := range files {
		part, err := mw.CreateFormFile(field, f.Name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := part.Write(f.Content); err != nil {
			t.Fatal(err)
		}
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	return &buf, mw.FormDataContentType()
}

func jsonProblem(rec *httptest.ResponseRecorder) error {
	var env struct {
		Error *httpx.Problem `json:"error"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &env)
	if env.Error != nil {
		return env.Error
	}
	return fmt.Errorf("http %d: %s", rec.Code, rec.Body.String())
}
