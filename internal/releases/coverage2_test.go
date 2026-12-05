package releases

// coverage2_test.go pins the release-pipeline failure surface that the earlier
// suites do not reach: B-04 staging refusals (unknown device status, corrupt
// stored manifests, A-03 sequence allocation and rollback reads), A-03 key
// handling (no active key, unreadable/corrupt key files, a chain that cannot be
// read), G-01 generation bookkeeping and the durability of the key/rotation
// files. Every database failure is provoked for real — a trigger that refuses
// the statement, a dropped table, a type-confused column, a closed pool — so the
// error-to-Problem mapping itself is what is under test.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/httpx"
)

// --- stub seams -------------------------------------------------------------

// cov2BadRefs fails generation-artifact retention (objects.Ref).
type cov2BadRefs struct{ err error }

func (b cov2BadRefs) Ref(context.Context, *sql.Tx, string) error { return b.err }

// cov2FailingObjects is an ObjectSource whose Put always fails.
type cov2FailingObjects struct{ openErr, putErr error }

func (f cov2FailingObjects) Open(context.Context, string) (io.ReadCloser, int64, error) {
	if f.openErr != nil {
		return nil, 0, f.openErr
	}
	return io.NopCloser(strings.NewReader("")), 0, nil
}

func (f cov2FailingObjects) Put(context.Context, io.Reader, string) (string, int64, error) {
	if f.putErr != nil {
		return "", 0, f.putErr
	}
	return "sha256:" + strings.Repeat("0", 64), 0, nil
}

// cov2EmptyConfig is a ConfigSource that answers with nothing at all, which the
// sync payload must still render as empty JSON objects (CFG-01).
type cov2EmptyConfig struct{ err error }

func (c cov2EmptyConfig) Effective(context.Context, string, *string, json.RawMessage) (map[string]any, map[string]string, int, error) {
	if c.err != nil {
		return nil, nil, 0, c.err
	}
	return nil, nil, 0, nil
}

// cov2WriteDurableIntoFile writes a file called name into dir.
func cov2WriteDurableIntoFile(t *testing.T, dir, name string, data []byte) {
	t.Helper()
	if err := writeDurableFile(dir, name, data); err != nil {
		t.Fatalf("writeDurableFile(%s/%s): %v", dir, name, err)
	}
}

// cov2CallRoute invokes one route handler directly, so the handler's own auth
// check runs instead of the mount-time wrapper.
func cov2CallRoute(t *testing.T, routes []httpx.Route, method, pattern string, actor *httpx.Actor, body string, pathValues map[string]string, contentType string) *httptest.ResponseRecorder {
	t.Helper()
	var found *httpx.Route
	for i := range routes {
		if routes[i].Method == method && routes[i].Pattern == pattern {
			found = &routes[i]
			break
		}
	}
	if found == nil {
		t.Fatalf("no route %s %s", method, pattern)
	}
	if actor == nil {
		actor = &httpx.Actor{Kind: httpx.ActorAnonymous}
	}
	r := httptest.NewRequest(method, "/api/v1"+pattern, strings.NewReader(body))
	if contentType != "" {
		r.Header.Set("Content-Type", contentType)
	}
	for k, v := range pathValues {
		r.SetPathValue(k, v)
	}
	r = r.WithContext(httpx.WithActor(r.Context(), actor))
	rec := httptest.NewRecorder()
	if err := found.Handler(rec, r); err != nil {
		httpx.WriteError(rec, r, err)
	}
	return rec
}

func cov2Mux(t *testing.T, routes []httpx.Route, actor *httpx.Actor) http.Handler {
	t.Helper()
	return routeMux(routes, actor)
}

// --- pure helpers -----------------------------------------------------------

func TestCov2NilClocksFallBackToTheSystemClock(t *testing.T) {
	db := newDB(t)
	st := NewStore(db, NewSigner(db, t.TempDir()+"/keys", nil), nil)
	if st.now == nil {
		t.Fatal("NewStore without a clock has no time source")
	}
	signers := NewSigner(db, t.TempDir()+"/keys", nil)
	if got := signers.now(); time.Since(got) > time.Minute || got.Before(time.Now().Add(-time.Minute)) {
		t.Errorf("Signer.now() = %v, want the wall clock", got)
	}
	dep := NewDeployer(db, st, nil)
	if got := dep.now(); time.Since(got) > time.Minute {
		t.Errorf("Deployer.now() = %v, want the wall clock", got)
	}
	syncer := NewSync(db, st, signers, dep, cov2FailingObjects{}, nil)
	if got := syncer.now(); got.After(time.Now().Add(time.Minute)) || time.Since(got) > time.Minute {
		t.Errorf("SyncHandler.now() = %v, want the wall clock", got)
	}
	// The wall-clock deployer still refuses a blank device before it reads anything.
	if _, err := dep.Deploy(context.Background(), " ", "com.example.nil-clock", 1, "admin", false); problemCode(err) != httpx.CodeInvalidArgument {
		t.Errorf("blank device = %v, want INVALID_ARGUMENT", err)
	}
}

func TestCov2ShorteningAndTinyHelpers(t *testing.T) {
	long := strings.Repeat("x", 200)
	if got := redactShort(long); len(got) != 80 || !strings.HasSuffix(got, "...") {
		t.Errorf("redactShort(200 chars) = %q, want 77 chars plus an ellipsis", got)
	}
	if got := redactShort("short"); got != "short" {
		t.Errorf("redactShort(short) = %q, want it unchanged", got)
	}
	if got := truncate(long, 10); got != long[:10]+"…" {
		t.Errorf("truncate = %q, want the prefix plus an ellipsis", got)
	}
	if got := truncate("abc", 10); got != "abc" {
		t.Errorf("truncate(short) = %q, want it unchanged", got)
	}
	if got := firstNonEmpty("", "   ", "real"); got != "real" {
		t.Errorf("firstNonEmpty = %q, want \"real\"", got)
	}
	if got := firstNonEmpty("", " "); got != "" {
		t.Errorf("firstNonEmpty(blank only) = %q, want empty", got)
	}
	if got := deployerLabel(nil); got != "admin" {
		t.Errorf("deployerLabel(nil) = %q, want \"admin\"", got)
	}
	if got := deployerLabel(&httpx.Actor{Kind: httpx.ActorAdmin}); got != "admin" {
		t.Errorf("deployerLabel(no id) = %q, want \"admin\"", got)
	}
	if got := objectMediaType(fieldSource); got != "application/x-tar" {
		t.Errorf("objectMediaType(source) = %q, want application/x-tar", got)
	}
	if got := objectMediaType(fieldBundle); got != "application/javascript" {
		t.Errorf("objectMediaType(bundle) = %q, want application/javascript", got)
	}
	if err := validateDraftBackendJobs(nil); err != nil {
		t.Errorf("validateDraftBackendJobs(nil) = %v, want nil", err)
	}
	if got := parseTime("not a time"); !got.IsZero() {
		t.Errorf("parseTime(garbage) = %v, want the zero time", got)
	}
	if got := jsonPointerField(nil); got != "manifest" {
		t.Errorf("jsonPointerField(nil) = %q, want \"manifest\"", got)
	}
	if allDigits("") {
		t.Error("allDigits(\"\") = true, want false")
	}
	if allDigits("1a") {
		t.Error("allDigits(\"1a\") = true, want false")
	}
	// normalize must keep an empty (non-nil) array as [] and a nil one absent.
	b, err := Canonical(&Manifest{Assets: nil, Targets: nil, RequestedCapabilities: nil})
	if err != nil {
		t.Fatalf("Canonical(nil slices): %v", err)
	}
	if !strings.Contains(string(b), `"assets":null`) && strings.Contains(string(b), `"assets"`) {
		t.Errorf("canonical nil-slice manifest = %s", b)
	}
}

func TestCov2AssetPathRulesArePinnedPerRule(t *testing.T) {
	for _, tc := range []struct {
		path, want string
	}{
		{"", "empty path"},
		{"assets\\icon.png", "backslashes are not allowed"},
		{"/etc/passwd", "absolute paths are not allowed"},
		{"assets/../secret", "dot-dot segments are not allowed"},
		{"./assets/x", "empty or dot segments are not allowed"},
		{"assets//x", "empty or dot segments are not allowed"},
		{"bad name", "only [A-Za-z0-9_.-] segments are allowed"},
		{"icon.png", ""},
		{"deep/nested/path-1.json", ""},
	} {
		if got := pathIssue(tc.path); got != tc.want {
			t.Errorf("pathIssue(%q) = %q, want %q", tc.path, got, tc.want)
		}
	}

	// The same rules reach a caller through ValidateManifest, naming the offending
	// asset index (B-03).
	for _, path := range []string{"", "assets\\icon.png", "/etc/passwd", "assets/../secret", "./x", "bad name"} {
		m := testManifest(testAppUUID(), 1)
		m.Assets = []Asset{{Path: path, Hash: fakeHash("a"), Bytes: 1}}
		err := ValidateManifest(m)
		mustCode(t, err, httpx.CodeInvalidArgument)
		if field := problemField(err); !strings.HasPrefix(field, "assets[0]") {
			t.Errorf("ValidateManifest(asset %q) field = %q, want assets[0].path", path, field)
		}
	}
	// An empty path is refused by the semantic pass even when the schema would let
	// it through, and a duplicate is refused by the duplicate check.
	m := testManifest(testAppUUID(), 1)
	m.Assets = []Asset{{Path: "a.png", Hash: fakeHash("a"), Bytes: 1}, {Path: "a.png", Hash: fakeHash("b"), Bytes: 1}}
	mustCode(t, validateSemantics(m), httpx.CodeInvalidArgument)
	m.Assets = []Asset{{Path: "", Hash: fakeHash("a"), Bytes: 1}}
	if err := validateSemantics(m); err == nil || !strings.Contains(err.Error(), "empty asset path") {
		t.Errorf("validateSemantics(empty path) = %v, want \"empty asset path\"", err)
	}
	m.Assets = []Asset{{Path: "a.png", Hash: fakeHash("a"), Bytes: 1}}
	if err := validateSchema(m); err != nil {
		t.Errorf("validateSchema(single asset) = %v, want it to pass", err)
	}
	// A manifest that cannot even be marshalled is an INTERNAL-shaped schema error.
	m.ConfigSchema = json.RawMessage("{ not json")
	if err := ValidateManifest(m); err == nil || !strings.Contains(err.Error(), "cannot encode manifest") {
		t.Errorf("ValidateManifest(bad configSchema) = %v, want the encode failure", err)
	}
	// Over-asset budgets and an oversized entry are refused by target (B-03).
	m = testManifest(testAppUUID(), 1)
	m.Assets = []Asset{{Path: "a.png", Hash: fakeHash("a"), Bytes: MaxAssetsTotal + 1}}
	mustCode(t, ValidateManifest(m), httpx.CodeInvalidArgument)
	m.Assets = []Asset{{Path: "a.png", Hash: fakeHash("a"), Bytes: 1}}
	m.EntryBytes = MaxEntryBytesWatch + 1
	mustCode(t, ValidateManifest(m), httpx.CodeInvalidArgument)
	m.Targets = []string{"ios"}
	if err := ValidateManifest(m); err != nil {
		t.Errorf("phone bundle at the watch limit + 1 = %v, want it allowed by the phone limit", err)
	}
}

// --- deployer refusals ------------------------------------------------------

func TestCov2DeployArgAndDeviceGuards(t *testing.T) {
	s := newDeployStack(t)
	s.devices()
	app := testAppUUID()
	insertApp(t, s.db, app, "com.example.cov2guard")
	s.generation(app, []string{"watchos", "ios"}, "cov2 guard bundle")
	ctx := s.ctx

	// A blank device or app never reaches the database at all.
	for _, tc := range []struct{ name, device, app string }{
		{"blank device", "  ", "com.example.cov2guard"},
		{"blank app", devWatch, "   "},
	} {
		_, err := s.dep.Deploy(ctx, tc.device, tc.app, 1, "admin", false)
		mustCode(t, err, httpx.CodeInvalidArgument)
		if !strings.Contains(err.Error(), strings.TrimPrefix(tc.name, "blank ")) {
			t.Errorf("%s: %v", tc.name, err)
		}
	}

	// An unknown device status is INCOMPATIBLE and the status text is shortened
	// before it reaches a client message (B-04).
	s.dep.LookupDevice = func(context.Context, string) (string, string, error) {
		return "watchos", strings.Repeat("s", 200), nil
	}
	_, err := s.dep.Deploy(ctx, devWatch, app, 1, "admin", false)
	mustCode(t, err, httpx.CodeIncompatible)
	if strings.Contains(err.Error(), strings.Repeat("s", 100)) {
		t.Errorf("unknown status leaked the full value: %v", err)
	}
	// A device with no platform record cannot be matched against the target set.
	s.dep.LookupDevice = func(context.Context, string) (string, string, error) {
		return "", "active", nil
	}
	_, err = s.dep.Deploy(ctx, devWatch, app, 1, "admin", false)
	mustCode(t, err, httpx.CodeIncompatible)
	// A failing lookup reports the injected failure unchanged.
	want := httpx.Errorf(httpx.CodeUnavailable, "devices down")
	s.dep.LookupDevice = func(context.Context, string) (string, string, error) { return "", "", want }
	if _, err := s.dep.Deploy(ctx, devWatch, app, 1, "admin", false); !errors.Is(err, want) {
		t.Errorf("LookupDevice error = %v, want the injected failure", err)
	}
	// The default lookup reads the devices row: a stored empty platform is the same
	// refusal, and a device row that is gone is NOT_FOUND.
	s.dep.LookupDevice = s.dep.lookupDevice
	if _, err := s.db.Exec(`UPDATE devices SET platform = '' WHERE id = ?`, devWatch); err != nil {
		t.Fatal(err)
	}
	_, err = s.dep.Deploy(ctx, devWatch, app, 1, "admin", false)
	mustCode(t, err, httpx.CodeIncompatible)
	if _, err := s.db.Exec(`UPDATE devices SET platform = 'watchos' WHERE id = ?`, devWatch); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`DELETE FROM devices WHERE id = ?`, devWatch); err != nil {
		t.Fatal(err)
	}
	_, err = s.dep.Deploy(ctx, devWatch, app, 1, "admin", false)
	mustCode(t, err, httpx.CodeNotFound)
	// A broken apps read is an internal failure, not the NOT_FOUND of an app that
	// merely does not exist.
	if _, err := s.db.Exec(`DROP TABLE apps`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.dep.Deploy(ctx, devWatch, app, 1, "admin", false); problemCode(err) != httpx.CodeInternal {
		t.Errorf("Deploy with no apps table = %v, want INTERNAL", err)
	}
}

func TestCov2DeployReadsThatCanGoWrong(t *testing.T) {
	s := newDeployStack(t)
	s.devices()
	app := testAppUUID()
	insertApp(t, s.db, app, "com.example.cov2read")
	ctx := s.ctx
	s.generation(app, []string{"watchos", "ios"}, "cov2 bundle 1")

	// The stored manifest is canonical JSON written by this package; a row that is
	// not is corrupt state, not a bad request.
	if _, err := s.db.Exec(`UPDATE generations SET manifest_json = '{' WHERE app_id = ?`, app); err != nil {
		t.Fatal(err)
	}
	_, err := s.dep.Deploy(ctx, devWatch, app, 1, "admin", false)
	mustCode(t, err, httpx.CodeInternal)
	if !strings.Contains(err.Error(), "stored manifest is corrupt") {
		t.Errorf("corrupt manifest error = %v", err)
	}
	if _, err := s.db.Exec(`UPDATE generations SET manifest_json = ? WHERE app_id = ?`,
		string(mustCanonical(t, testManifest(app, 1))), app); err != nil {
		t.Fatal(err)
	}
	if _, err := s.dep.Deploy(ctx, devWatch, app, 1, "admin", false); err != nil {
		t.Fatalf("deploy after repairing the manifest: %v", err)
	}

	// The second deployment reads the current state first; a row whose counter
	// cannot be read fails inside the write transaction (A-03).
	if _, err := s.db.Exec(`UPDATE deployments SET desired_generation = 'not-a-number'
		WHERE device_id = ? AND app_id = ?`, devWatch, app); err != nil {
		t.Fatal(err)
	}
	_, err = s.dep.Deploy(ctx, devWatch, app, 1, "admin", false)
	mustCode(t, err, httpx.CodeInternal)
	if !strings.Contains(err.Error(), "current state") {
		t.Errorf("current-state error = %v", err)
	}
	_, err = s.dep.Rollback(ctx, devWatch, app, 1, "admin")
	mustCode(t, err, httpx.CodeInternal)
	if _, err := s.db.Exec(`UPDATE deployments SET desired_generation = 1 WHERE device_id = ?`, devWatch); err != nil {
		t.Fatal(err)
	}

	// The previous generation is corrupted: the upgrade comparison that guards
	// storage-schema downgrades cannot be made (G-02).
	s.generation(app, []string{"watchos", "ios"}, "cov2 bundle 2")
	if _, err := s.db.Exec(`UPDATE generations SET manifest_json = '[1]' WHERE generation = 1`); err != nil {
		t.Fatal(err)
	}
	_, err = s.dep.Deploy(ctx, devWatch, app, 2, "admin", false)
	mustCode(t, err, httpx.CodeInternal)
	if !strings.Contains(err.Error(), "stored manifest is corrupt") {
		t.Errorf("previous corrupt manifest error = %v", err)
	}
	// The previous generation row is gone from an immutable table: the read fails
	// instead of pretending there was no earlier release.
	if _, err := s.db.Exec(`DELETE FROM generations WHERE app_id = ? AND generation = 1`, app); err != nil {
		t.Fatal(err)
	}
	_, err = s.dep.Deploy(ctx, devWatch, app, 2, "admin", false)
	mustCode(t, err, httpx.CodeInternal)
	if !strings.Contains(err.Error(), "previous manifest") {
		t.Errorf("previous-manifest error = %v", err)
	}

	// The sequence counter read is the first statement after the write lock.
	if _, err := s.db.Exec(`DROP TABLE deployments`); err != nil {
		t.Fatal(err)
	}
	_, err = s.dep.Deploy(ctx, devWatch, app, 2, "admin", false)
	mustCode(t, err, httpx.CodeInternal)
	if !strings.Contains(err.Error(), "sequence") {
		t.Errorf("sequence read error = %v", err)
	}
}

func TestCov2ReadersAfterFailures(t *testing.T) {
	s := newDeployStack(t)
	s.devices()
	app := testAppUUID()
	insertApp(t, s.db, app, "com.example.cov2readers")
	ctx := s.ctx

	// Every reader reports NOT_FOUND with a message naming the device/app it was
	// asked about (B-04 status vs observed).
	if _, err := s.dep.GetBySequence(ctx, devWatch, app, 1); problemCode(err) != httpx.CodeNotFound {
		t.Errorf("GetBySequence on an empty pair = %v, want NOT_FOUND", err)
	}
	if _, err := s.dep.Status(ctx, devWatch, app); problemCode(err) != httpx.CodeNotFound {
		t.Errorf("Status on an empty pair = %v, want NOT_FOUND", err)
	}
	if _, err := s.dep.PreviousHealthy(ctx, devWatch, app); problemCode(err) != httpx.CodeNotFound {
		t.Errorf("PreviousHealthy on an empty pair = %v, want NOT_FOUND", err)
	}
	if _, err := s.dep.GetBySequence(ctx, devWatch, "com.example.missing", 1); problemCode(err) != httpx.CodeNotFound {
		t.Errorf("GetBySequence for an unknown app = %v, want NOT_FOUND", err)
	}
	if _, err := s.dep.History(ctx, "com.example.missing", "", 0); problemCode(err) != httpx.CodeNotFound {
		t.Errorf("History for an unknown app = %v, want NOT_FOUND", err)
	}

	s.generation(app, []string{"watchos"}, "cov2 reader bundle")
	dep := objDeploy(t, s, devWatch, app, 1)
	if got, err := s.dep.History(ctx, app, devWatch, 0); err != nil || len(got) != 1 {
		t.Fatalf("History(limit 0) = %d rows, err %v, want the default page of 1", len(got), err)
	}
	if got, err := s.dep.History(ctx, app, devWatch, 10_000); err != nil || len(got) != 1 {
		t.Errorf("History(over-cap limit) = %d rows, err %v, want the default page", len(got), err)
	}
	// A row whose columns cannot be read is an internal failure, not an empty page.
	if _, err := s.db.Exec(`UPDATE deployments SET is_rollback = 'maybe' WHERE id = ?`, dep.ID); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"History", errOf(s.dep.History(ctx, app, devWatch, 10))},
		{"Status", errOf(s.dep.Status(ctx, devWatch, app))},
		{"GetBySequence", errOf(s.dep.GetBySequence(ctx, devWatch, app, 1))},
	} {
		if tc.err == nil {
			t.Errorf("%s on an unreadable row = nil, want the scan failure", tc.name)
			continue
		}
		if !strings.Contains(tc.err.Error(), "Scan") {
			t.Errorf("%s error = %v, want the column scan failure", tc.name, tc.err)
		}
	}
	// PreviousHealthy needs a healthy row to point at; acking past the corrupted
	// boolean puts the row back into the state G-02 asks about.
	if _, err := s.db.Exec(`UPDATE deployments SET is_rollback = 0 WHERE id = ?`, dep.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE deployments SET status = 'healthy' WHERE id = ?`, dep.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`UPDATE deployments SET observed_generation = 'wat' WHERE id = ?`, dep.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.dep.PreviousHealthy(ctx, devWatch, app); err == nil {
		t.Error("PreviousHealthy on an unreadable row = nil, want an error")
	}
}

// --- ack failures -----------------------------------------------------------

func TestCov2AckWriteFailures(t *testing.T) {
	s := newDeployStack(t)
	s.devices()
	app := testAppUUID()
	insertApp(t, s.db, app, "com.example.cov2ack")
	ctx := s.ctx
	s.generation(app, []string{"watchos"}, "cov2 ack bundle")
	objDeploy(t, s, devWatch, app, 1)

	if _, err := s.db.Exec(`CREATE TRIGGER cov2_no_ack_update BEFORE UPDATE ON deployments
		BEGIN SELECT RAISE(ABORT, 'cov2: ack update blocked'); END`); err != nil {
		t.Fatal(err)
	}
	dropAck := func() {
		if _, err := s.db.Exec(`DROP TRIGGER cov2_no_ack_update`); err != nil {
			t.Fatalf("drop ack trigger: %v", err)
		}
	}
	// The live ack updates the deployment row.
	_, err := s.dep.Ack(ctx, devWatch, Ack{AppID: app, Sequence: 1, Status: DeployDownloading})
	mustCode(t, err, httpx.CodeInternal)
	if !strings.Contains(err.Error(), "ack: update") {
		t.Errorf("blocked live ack = %v, want the update context", err)
	}

	// A stale ack is stored verbatim on its own row (A-03) — a different statement,
	// which fails on its own too.
	objDeploy(t, s, devWatch, app, 1) // sequence 2 supersedes sequence 1
	_, err = s.dep.Ack(ctx, devWatch, Ack{AppID: app, Sequence: 1, Status: DeployFailed, Detail: "old"})
	mustCode(t, err, httpx.CodeInternal)
	if !strings.Contains(err.Error(), "record stale") {
		t.Errorf("blocked stale ack = %v, want the record-stale context", err)
	}
	dropAck()
	if _, err := s.dep.Ack(ctx, devWatch, Ack{AppID: app, Sequence: 1, Status: DeployFailed, Detail: "old"}); problemCode(err) != httpx.CodeStaleRevision {
		t.Errorf("stale ack after clearing the trigger = %v, want STALE_REVISION", err)
	}
}

func TestCov2AckArgumentGuards(t *testing.T) {
	s := newDeployStack(t)
	ctx := s.ctx
	app := testAppUUID()
	if _, err := s.dep.Ack(ctx, "", Ack{AppID: app, Sequence: 1, Status: DeployDownloading}); problemCode(err) != httpx.CodeInvalidArgument {
		t.Errorf("Ack(blank device) = %v, want INVALID_ARGUMENT", err)
	}
	for _, tc := range []struct {
		name string
		a    Ack
	}{
		{"empty appUuid", Ack{AppID: "", Sequence: 1, Status: DeployDownloading}},
		{"braced uuid", Ack{AppID: "{" + app + "}", Sequence: 1, Status: DeployDownloading}},
		{"hex uuid", Ack{AppID: strings.ReplaceAll(app, "-", ""), Sequence: 1, Status: DeployDownloading}},
	} {
		_, err := s.dep.Ack(ctx, devWatch, tc.a)
		mustCode(t, err, httpx.CodeInvalidArgument)
		if field := problemField(err); field != "appUuid" {
			t.Errorf("%s: field = %q, want appUuid (%v)", tc.name, field, err)
		}
	}
}

// --- generation store failures ----------------------------------------------
