package releases

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/testutil"
)

// stack bundles a fresh control DB with a releases Store and its signer.
type stack struct {
	ctx    context.Context
	db     *sql.DB
	store  *Store
	signer *Signer
	clk    *testutil.Clock
}

func newReleaseStack(t *testing.T) *stack {
	t.Helper()
	db := newDB(t)
	insertApp(t, db, testAppUUID(), "com.example.release-test")
	clk := testutil.NewClock()
	s := NewSigner(db, t.TempDir()+"/keys", clk.Now)
	return &stack{ctx: context.Background(), db: db, store: NewStore(db, s, clk.Now), signer: s, clk: clk}
}

func TestGenerationNumberingAndParents(t *testing.T) {
	tc := newReleaseStack(t)
	ctx, st, signer, clk := tc.ctx, tc.store, tc.signer, tc.clk
	var prev *int64
	for want := int64(1); want <= 3; want++ {
		m := testManifest(testAppUUID(), 999) // caller's generation must be ignored
		g, err := st.Create(ctx, testAppUUID(), m, "admin@test")
		if err != nil {
			t.Fatalf("Create %d: %v", want, err)
		}
		if g.Generation != want {
			t.Fatalf("generation = %d, want %d", g.Generation, want)
		}
		if g.Parent == nil && prev != nil {
			t.Fatalf("generation %d has no parent link", want)
		}
		if g.Parent != nil && prev != nil && *g.Parent != *prev {
			t.Fatalf("generation %d parent = %d, want %d", want, *g.Parent, *prev)
		}
		if want == 1 && g.Parent != nil {
			t.Errorf("first generation must have no parent, got %d", *g.Parent)
		}
		if g.CreatedAt != clk.Now() {
			t.Errorf("created_at = %v, want %v", g.CreatedAt, clk.Now())
		}
		if g.ID == "" || g.KeyID == "" || g.Signature == "" || g.BundleObject == "" {
			t.Errorf("incomplete row: %+v", g)
		}
		// Object columns carry the manifest's own hashes, not the manifest digest.
		if g.BundleObject != m.EntryObject || g.BundleObject == g.ManifestHash {
			t.Errorf("bundle_object = %q, want entry object %q", g.BundleObject, m.EntryObject)
		}
		if g.SourceObject != m.SourceObject {
			t.Errorf("source_object = %q, want %q", g.SourceObject, m.SourceObject)
		}
		if g.BackendObject != "" {
			t.Errorf("backend_object = %q for a backend-less manifest", g.BackendObject)
		}
		if g.Pinned {
			t.Error("new generations start unpinned")
		}
		if m.Generation != 999 {
			t.Error("Create must not mutate the caller's manifest")
		}
		// Stored manifest text is canonical and its hash matches.
		if g.ManifestHash != ManifestHash([]byte(g.ManifestJSON)) {
			t.Errorf("manifest_hash mismatch for generation %d", want)
		}
		var parsed Manifest
		if err := json.Unmarshal([]byte(g.ManifestJSON), &parsed); err != nil {
			t.Fatalf("stored manifest is not JSON: %v", err)
		}
		if parsed.Generation != want || parsed.CreatedAt != formatTime(clk.Now()) {
			t.Errorf("stored manifest gen=%d created=%s", parsed.Generation, parsed.CreatedAt)
		}
		if string(mustCanonical(t, &parsed)) != g.ManifestJSON {
			t.Error("stored manifest is not canonical")
		}
		mustVerify(t, g.Signed(), trustMap(t, signer))
		prev = &g.Generation
		clk.Advance(60_000_000_000) // one minute
	}

	// A second app numbers independently from 1.
	app2 := appUUIDs[1]
	insertApp(t, tc.db, app2, "com.example.other")
	g2, err := st.Create(ctx, app2, testManifest(app2, 1), "admin@test")
	if err != nil {
		t.Fatalf("Create app2: %v", err)
	}
	if g2.Generation != 1 || g2.Parent != nil {
		t.Errorf("app2 first generation = %d parent %v", g2.Generation, g2.Parent)
	}
}

func TestGenerationGetListLatestPinned(t *testing.T) {
	tc := newReleaseStack(t)
	ctx, st := tc.ctx, tc.store
	for i := 0; i < 3; i++ {
		if _, err := st.Create(ctx, testAppUUID(), testManifest(testAppUUID(), 1), "admin@test"); err != nil {
			t.Fatal(err)
		}
	}
	g, err := st.Get(ctx, testAppUUID(), 2)
	if err != nil || g.Generation != 2 {
		t.Fatalf("Get = %+v, %v", g, err)
	}
	if _, err := st.Get(ctx, testAppUUID(), 99); err == nil {
		t.Fatal("Get of a missing generation must fail")
	} else if problemCode(err) != httpx.CodeNotFound {
		t.Errorf("Get code = %s, want NOT_FOUND", problemCode(err))
	}
	list, err := st.List(ctx, testAppUUID())
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 3 || list[0].Generation != 3 || list[2].Generation != 1 {
		t.Fatalf("list order = %v", []any{list[0].Generation, list[2].Generation})
	}
	if list[0].Parent == nil || *list[0].Parent != 2 {
		t.Errorf("list parent = %v", list[0].Parent)
	}
	if empty, err := st.List(ctx, appUUIDs[2]); err != nil || len(empty) != 0 {
		t.Errorf("List of an app without generations = %v, %v", empty, err)
	}
	latest, err := st.Latest(ctx, testAppUUID())
	if err != nil || latest.Generation != 3 {
		t.Fatalf("Latest = %+v, %v", latest, err)
	}
	if _, err := st.Latest(ctx, appUUIDs[2]); err == nil || problemCode(err) != httpx.CodeNotFound {
		t.Errorf("Latest with no generations = %v", err)
	}

	if err := st.SetPinned(ctx, testAppUUID(), 2, true); err != nil {
		t.Fatal(err)
	}
	pinned, err := st.Get(ctx, testAppUUID(), 2)
	if err != nil || !pinned.Pinned {
		t.Fatalf("pinned = %+v, %v", pinned, err)
	}
	if err := st.SetPinned(ctx, testAppUUID(), 2, false); err != nil {
		t.Fatal(err)
	}
	if unpinned, _ := st.Get(ctx, testAppUUID(), 2); unpinned.Pinned {
		t.Error("unpin failed")
	}
	if err := st.SetPinned(ctx, testAppUUID(), 42, true); err == nil || problemCode(err) != httpx.CodeNotFound {
		t.Errorf("SetPinned on a missing generation = %v", err)
	}
}

func TestGenerationSignedRoundTrips(t *testing.T) {
	tc := newReleaseStack(t)
	ctx, st, signer := tc.ctx, tc.store, tc.signer
	m := testManifest(testAppUUID(), 1)
	m.Backend = &Backend{Kind: "oci", Image: "ghcr.io/example/backend@sha256:" + strings.Repeat("a", 64)}
	m.ConfigSchema = json.RawMessage(`{"type":"object","properties":{"n":{"type":"integer"}}}`)
	g, err := st.Create(ctx, testAppUUID(), m, "cli:qwen")
	if err != nil {
		t.Fatal(err)
	}
	// An OCI backend is pinned by image digest, so it records no object hash.
	if g.BackendObject != "" {
		t.Errorf("backend_object = %q for an OCI backend", g.BackendObject)
	}
	// A content-addressed backend records its object hash.
	m2 := testManifest(testAppUUID(), 2)
	m2.Backend = &Backend{Kind: "wasm-js", Object: fakeHash("backend.js")}
	g2, err := st.Create(ctx, testAppUUID(), m2, "cli:qwen")
	if err != nil {
		t.Fatal(err)
	}
	if g2.BackendObject != m2.Backend.Object {
		t.Errorf("backend_object = %q, want %q", g2.BackendObject, m2.Backend.Object)
	}
	sr := g.Signed()
	if sr.Alg != Alg || sr.KeyID != g.KeyID || sr.Manifest != g.ManifestJSON {
		t.Errorf("Signed() = %+v", sr)
	}
	got := mustVerify(t, sr, trustMap(t, signer))
	if got.AppID != m.AppID || len(got.Assets) != 2 || got.ConfigSchema == nil {
		t.Errorf("verified manifest = %+v", got)
	}
	// Envelope round-trips through JSON unchanged.
	text, err := json.Marshal(sr)
	if err != nil {
		t.Fatal(err)
	}
	again, err := ParseSignedRelease(text)
	if err != nil {
		t.Fatal(err)
	}
	if again.Manifest != sr.Manifest || again.Signature != sr.Signature || again.KeyID != sr.KeyID || again.Alg != sr.Alg {
		t.Error("signed release envelope did not round-trip")
	}
	if _, err := ParseSignedRelease([]byte("{")); err == nil {
		t.Error("ParseSignedRelease must reject malformed JSON")
	}
}

func TestGenerationCreateRejectsBadInput(t *testing.T) {
	tc := newReleaseStack(t)
	ctx, st := tc.ctx, tc.store
	_, err := st.Create(ctx, testAppUUID(), nil, "admin")
	mustCode(t, err, httpx.CodeInvalidArgument)

	m := testManifest(testAppUUID(), 1)
	_, err = st.Create(ctx, appUUIDs[1], m, "admin")
	mustCode(t, err, httpx.CodeInvalidArgument)
	mustField(t, err, "appUuid")

	_, err = st.Create(ctx, "", m, "admin")
	mustCode(t, err, httpx.CodeInvalidArgument)

	_, err = st.Create(ctx, testAppUUID(), m, "")
	mustCode(t, err, httpx.CodeInvalidArgument)
	mustField(t, err, "createdBy")

	// Unknown app: NOT_FOUND, and no generation row is left behind.
	_, err = st.Create(ctx, appUUIDs[2], testManifest(appUUIDs[2], 1), "admin")
	mustCode(t, err, httpx.CodeNotFound)
	if _, err := st.Latest(ctx, appUUIDs[2]); problemCode(err) != httpx.CodeNotFound {
		t.Errorf("unknown app should have no generations: %v", err)
	}

	// Validation runs after numbering, so an invalid bundle stores nothing.
	bad := testManifest(testAppUUID(), 1)
	bad.Assets[0].Path = "../escape"
	if _, err := st.Create(ctx, testAppUUID(), bad, "admin"); err == nil {
		t.Fatal("Create must reject a traversable asset path")
	} else {
		mustField(t, err, "assets[0].path")
	}
	if _, err := st.Latest(ctx, testAppUUID()); problemCode(err) != httpx.CodeNotFound {
		t.Errorf("rejected Create must not store a generation: %v", err)
	}
}

// TestGenerationConcurrentCreate checks that five parallel deploys get unique,
// consecutive generation numbers with intact parent links.
func TestGenerationConcurrentCreate(t *testing.T) {
	tc := newReleaseStack(t)
	ctx, st, signer := tc.ctx, tc.store, tc.signer
	const n = 5
	var (
		wg   sync.WaitGroup
		mu   sync.Mutex
		errs []string
		gens []int64
	)
	// One key must exist before the parallel writers start.
	if _, _, err := signer.EnsureKey(ctx); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			g, err := st.Create(ctx, testAppUUID(), testManifest(testAppUUID(), 1), "admin@test")
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				errs = append(errs, err.Error())
				return
			}
			gens = append(gens, g.Generation)
		}(i)
	}
	wg.Wait()
	if len(errs) != 0 {
		t.Fatalf("concurrent Create errors: %v", errs)
	}
	seen := map[int64]bool{}
	for _, g := range gens {
		if g < 1 || g > n || seen[g] {
			t.Fatalf("generations = %v, want 1..%d unique", gens, n)
		}
		seen[g] = true
	}
	list, err := st.List(ctx, testAppUUID())
	if err != nil || len(list) != n {
		t.Fatalf("List = %d rows, %v", len(list), err)
	}
	for _, g := range list {
		if g.Generation == 1 && g.Parent != nil {
			t.Errorf("generation 1 has parent %d", *g.Parent)
		}
		if g.Generation > 1 && (g.Parent == nil || *g.Parent != g.Generation-1) {
			t.Errorf("generation %d parent = %v", g.Generation, g.Parent)
		}
	}
}

func TestGenerationUsesExistingKeyOnlyOnce(t *testing.T) {
	tc := newReleaseStack(t)
	ctx, st, signer := tc.ctx, tc.store, tc.signer
	before, err := signer.TrustRoot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(before) != 0 {
		t.Fatalf("stack should start keyless, got %v", before)
	}
	if _, err := st.Create(ctx, testAppUUID(), testManifest(testAppUUID(), 1), "admin"); err != nil {
		t.Fatal(err)
	}
	after, err := signer.TrustRoot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != 1 || after[0].Status != "active" {
		t.Fatalf("Create must leave exactly one active key, got %v", after)
	}
	if _, err := st.Create(ctx, testAppUUID(), testManifest(testAppUUID(), 2), "admin"); err != nil {
		t.Fatal(err)
	}
	after2, _ := signer.TrustRoot(ctx)
	if len(after2) != 1 {
		t.Fatalf("second Create added keys: %v", after2)
	}
}
