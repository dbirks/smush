package snapshots

import (
	"archive/tar"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/dbirks/smush/internal/appdata"
	"github.com/dbirks/smush/internal/audit"
	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/objects"
	"github.com/dbirks/smush/internal/releases"
	"github.com/dbirks/smush/internal/testutil"
)

// env is the wiring a test needs: control DB, object store, app-data manager and a service.
type env struct {
	t        *testing.T
	db       *sql.DB
	objs     *objects.Store
	apps     *appdata.Manager
	keys     *StaticKeySource
	clk      *testutil.Clock
	svc      *Service
	dir      string
	gens     *releases.Store
	mux      http.Handler
	scope    string
	serverID string
}

func newEnv(t *testing.T) *env {
	return newEnvServer(t, mustServerID(t))
}

// mustServerID mints a distinct stable server id per test env (M4-002 cross-server tests).
func mustServerID(t *testing.T) string {
	t.Helper()
	id, err := uuid.NewV7()
	if err != nil {
		t.Fatal(err)
	}
	return id.String()
}

// ctx is the tests' background context.
func (e *env) ctx() context.Context { return context.Background() }

// newEnvServer wires the env with an explicit stable server id bound into backup identities.
func newEnvServer(t *testing.T, serverID string) *env {
	t.Helper()
	db := testutil.DB(t)
	dir := t.TempDir()
	clk := testutil.NewClock()
	if _, err := db.Exec(`CREATE TABLE schema_migrations (version TEXT PRIMARY KEY, applied_at TEXT NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO schema_migrations (version, applied_at) VALUES ('007_grant_revocations', ?)`, clk.Now().Add(-time.Second).Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	objs, err := objects.New(dir+"/objects", db, clk.Now)
	if err != nil {
		t.Fatal(err)
	}
	apps, err := appdata.NewManager(dir+"/data", clk.Now)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = apps.Close() })
	keys, err := NewStaticKeySource("v1", make([]byte, 32), nil)
	if err != nil {
		t.Fatal(err)
	}
	gens := releases.NewStore(db, nil, clk.Now)
	svc, err := New(Options{
		DB: db, Objects: objs, Apps: apps, Keys: keys, Generations: gens,
		Audit: audit.New(db, clk.Now), Now: clk.Now, ServerID: serverID,
	})
	if err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, db: db, objs: objs, apps: apps, keys: keys, clk: clk, svc: svc, dir: dir, gens: gens, serverID: serverID}
	e.mux = e.routesMux("admin")
	return e
}

// routesMux mounts the service routes with the scope check internal/api applies.
func (e *env) routesMux(scope string) http.Handler {
	m := http.NewServeMux()
	for _, rt := range e.svc.Routes() {
		h := rt.Handler
		required := rt.Scope
		if required == "" {
			required = scope
		}
		m.HandleFunc(rt.Method+" "+rt.Pattern, func(w http.ResponseWriter, r *http.Request) {
			actor := httpx.ActorFrom(r.Context())
			if rt.Auth == httpx.AuthAdmin && !actor.HasScope(required) {
				httpx.WriteError(w, r, errForbidden("scope %q required", rt.Scope))
				return
			}
			if err := h(w, r); err != nil {
				httpx.WriteError(w, r, err)
			}
		})
	}
	return m
}

// app inserts an apps row and returns its id.
func (e *env) app(appKey string) string {
	e.t.Helper()
	id := uuid.Must(uuid.NewV7()).String()
	now := e.clk.Now().UTC().Format(time.RFC3339)
	_, err := e.db.Exec(`INSERT INTO apps (id, app_key, slug, display_name, status, created_at, updated_at)
		VALUES (?, ?, ?, ?, 'active', ?, ?)`, id, appKey, strings.TrimPrefix(appKey, "com.example."), appKey, now, now)
	if err != nil {
		e.t.Fatalf("insert app: %v", err)
	}
	return id
}

// secret inserts a vault row holding value; a config export must never leak it.
func (e *env) secret(name, value string) {
	e.t.Helper()
	if _, err := e.db.Exec(`INSERT INTO secrets (id, name, version, ciphertext, key_version, created_at, revoked_at)
		VALUES (?, ?, 1, ?, 1, ?, NULL)`,
		uuid.Must(uuid.NewV7()).String(), name, []byte(value), e.clk.Now().UTC().Format(time.RFC3339)); err != nil {
		e.t.Fatalf("insert secret: %v", err)
	}
}

// signingKey inserts the signing_keys row that generations.key_id references.
func (e *env) signingKey(keyID string) {
	e.t.Helper()
	if _, err := e.db.Exec(`INSERT INTO signing_keys (key_id, public_key, private_ref, status, created_at, rotated_from)
		VALUES (?, 'placeholder-public-key', 'keys/fake.key', 'active', ?, NULL)`,
		keyID, e.clk.Now().UTC().Format(time.RFC3339)); err != nil {
		e.t.Fatalf("insert signing key: %v", err)
	}
}

// auditEvent appends one audit row with a distinctive context value.
func (e *env) auditEvent(action, detail string) {
	e.t.Helper()
	log := audit.New(e.db, e.clk.Now)
	if err := log.Record(context.Background(), audit.Event{
		Action: action, Target: "test", Outcome: audit.OK,
		Context: map[string]any{"detail": detail},
	}); err != nil {
		e.t.Fatalf("audit: %v", err)
	}
}

// generation records a generations row referencing a source archive object.
func (e *env) generation(appID string, gen int64, sourceHash, bundleHash string) {
	e.t.Helper()
	for _, h := range []string{sourceHash, bundleHash} {
		if h == "" {
			continue
		}
		if _, err := e.db.Exec(`INSERT INTO objects (hash, size, media_type, refcount, created_at, last_ref_at)
			VALUES (?, 1, 'application/octet-stream', 0, ?, NULL) ON CONFLICT(hash) DO NOTHING`,
			h, e.clk.Now().UTC().Format(time.RFC3339)); err != nil {
			e.t.Fatalf("object row: %v", err)
		}
	}
	manifest := `{"schemaVersion":1}`
	var src any
	if sourceHash != "" {
		src = sourceHash
	}
	if _, err := e.db.Exec(`INSERT INTO generations (id, app_id, generation, manifest_json, manifest_hash,
			signature, key_id, source_object, bundle_object, created_by, pinned, created_at)
		VALUES (?, ?, ?, ?, 'sha256:manifest', 'sig', 'key-test', ?, ?, 'tester', 0, ?)`,
		uuid.Must(uuid.NewV7()).String(), appID, gen, manifest, src, bundleHash,
		e.clk.Now().UTC().Format(time.RFC3339)); err != nil {
		e.t.Fatalf("generation row: %v", err)
	}
}

// device inserts a devices row and returns its id.
func (e *env) device(label string) string {
	e.t.Helper()
	id := uuid.Must(uuid.NewV7()).String()
	now := e.clk.Now().UTC().Format(time.RFC3339)
	if _, err := e.db.Exec(`INSERT INTO devices (id, label, platform, jwk_thumbprint, public_jwk, runtime_version,
			features, status, created_at, last_seen_at, revoked_at)
			VALUES (?, ?, 'preview', ?, '{"kty":"EC"}', '1.0.0', '{}', 'active', ?, ?, NULL)`,
		id, label, "thumb-"+id, now, now); err != nil {
		e.t.Fatalf("insert device: %v", err)
	}
	return id
}

// deployment inserts a deployments row for the app/device pair.
func (e *env) deployment(appID, deviceID string, gen int64) {
	e.t.Helper()
	now := e.clk.Now().UTC().Format(time.RFC3339)
	if _, err := e.db.Exec(`INSERT INTO deployments (id, device_id, app_id, sequence, desired_generation,
			observed_generation, status, detail, is_rollback, created_by, created_at, updated_at)
			VALUES (?, ?, ?, 1, ?, ?, 'healthy', 'deployed', 0, 'tester', ?, ?)`,
		uuid.Must(uuid.NewV7()).String(), deviceID, appID, gen, gen, now, now); err != nil {
		e.t.Fatalf("insert deployment: %v", err)
	}
}

// grant inserts an app grant; revoked puts revoked_at, which a config export must not carry.
func (e *env) grant(appID, capability, decision string, revoked bool) {
	e.t.Helper()
	now := e.clk.Now().UTC().Format(time.RFC3339)
	revokedAt := any(nil)
	if revoked {
		revokedAt = now
	}
	if _, err := e.db.Exec(`INSERT INTO grants (id, app_id, device_id, capability, decision, constraints,
			expires_at, created_by, created_at, revoked_at)
			VALUES (?, ?, NULL, ?, ?, '{}', NULL, 'tester', ?, ?)`,
		uuid.Must(uuid.NewV7()).String(), appID, capability, decision, now, revokedAt); err != nil {
		e.t.Fatalf("insert grant: %v", err)
	}
}

// appConfig inserts an app_configs row (plaintext config values, never secrets).
func (e *env) appConfig(appID, values string) {
	e.appConfigV(appID, 1, values)
}

// appConfigV inserts an app_configs row with an explicit version (app_configs is unique per
// (app_id, device_id, version)).
func (e *env) appConfigV(appID string, version int, values string) {
	e.t.Helper()
	if _, err := e.db.Exec(`INSERT INTO app_configs (id, app_id, device_id, version, values_json, created_by, created_at)
		VALUES (?, ?, NULL, ?, ?, 'tester', ?)`,
		uuid.Must(uuid.NewV7()).String(), appID, version, values, e.clk.Now().UTC().Format(time.RFC3339)); err != nil {
		e.t.Fatalf("insert app config: %v", err)
	}
}

func (e *env) mustPut(ctx context.Context, b []byte) string {
	e.t.Helper()
	hash, err := e.objs.PutBytes(ctx, b, "application/octet-stream")
	if err != nil {
		e.t.Fatalf("put object: %v", err)
	}
	return hash
}

// kv writes one app-data entry.
func (e *env) kv(appID, key string, value any) {
	e.t.Helper()
	db, err := e.apps.Open(appID)
	if err != nil {
		e.t.Fatalf("open app data: %v", err)
	}
	b, err := json.Marshal(value)
	if err != nil {
		e.t.Fatal(err)
	}
	if err := db.Set(context.Background(), key, b); err != nil {
		e.t.Fatalf("set %s: %v", key, err)
	}
}

// readKV returns every live entry of an app namespace.
func (e *env) readKV(appID string) map[string]string {
	e.t.Helper()
	db, err := e.apps.Open(appID)
	if err != nil {
		e.t.Fatal(err)
	}
	all, err := db.All(context.Background())
	if err != nil {
		e.t.Fatal(err)
	}
	out := make(map[string]string, len(all))
	for _, en := range all {
		out[en.Key] = string(en.Value)
	}
	return out
}

// request calls the mounted routes as an admin actor.
func (e *env) request(method, path string, body any, scopes ...string) *httptest.ResponseRecorder {
	e.t.Helper()
	var reader *strings.Reader
	if body == nil {
		reader = strings.NewReader("")
	} else {
		b, err := json.Marshal(body)
		if err != nil {
			e.t.Fatal(err)
		}
		reader = strings.NewReader(string(b))
	}
	req := httptest.NewRequest(method, path, reader)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	kind := "admin"
	if len(scopes) == 0 {
		scopes = []string{"admin"}
	}
	if scopes[0] == "none" {
		kind = "anonymous"
		scopes = nil
	}
	ctx := httpx.WithActor(req.Context(), &httpx.Actor{Kind: httpx.ActorKind(kind), ID: "tester", Scopes: scopes})
	ctx = httpx.WithRequestID(ctx, "req-test")
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, req.WithContext(ctx))
	return rec
}

// requestAs calls the mounted routes with an explicit actor.
func (e *env) requestAs(method, path string, body any, actor *httpx.Actor) *httptest.ResponseRecorder {
	e.t.Helper()
	var reader *strings.Reader
	if body == nil {
		reader = strings.NewReader("")
	} else {
		b, err := json.Marshal(body)
		if err != nil {
			e.t.Fatal(err)
		}
		reader = strings.NewReader(string(b))
	}
	req := httptest.NewRequest(method, path, reader)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	ctx := httpx.WithActor(req.Context(), actor)
	ctx = httpx.WithRequestID(ctx, "req-test")
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, req.WithContext(ctx))
	return rec
}

// decodeProblem reads the structured error out of a response.
func decodeProblem(t *testing.T, rec *httptest.ResponseRecorder) httpx.Problem {
	t.Helper()
	var body struct {
		Error httpx.Problem `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode %q: %v", rec.Body.String(), err)
	}
	return body.Error
}

// tarOf builds an archive from path -> content, in the given order, with fixed metadata.
func tarOf(t *testing.T, files [][2]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, f := range files {
		hdr := &tar.Header{
			Name: f[0], Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(f[1])),
			ModTime: time.Unix(0, 0).UTC(), Format: tar.FormatUSTAR,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("tar header %s: %v", f[0], err)
		}
		if _, err := tw.Write([]byte(f[1])); err != nil {
			t.Fatalf("tar write %s: %v", f[0], err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// decodeJSON fails the test unless the recorder holds 2xx JSON decodable into v.
func decodeJSON(t *testing.T, rec *httptest.ResponseRecorder, v any) {
	t.Helper()
	if rec.Code < 200 || rec.Code > 299 {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	if err := json.Unmarshal(rec.Body.Bytes(), v); err != nil {
		t.Fatalf("decode body %s: %v", rec.Body.String(), err)
	}
}
