package releases

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/testutil"
)

// rotateTo performs n rotations, advancing the clock one second each so
// created_at ordering is unambiguous.
func rotateTo(t *testing.T, s *Signer, clk *testutil.Clock, ctx context.Context, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		if _, _, err := s.Rotate(ctx); err != nil {
			t.Fatalf("rotation %d: %v", i+1, err)
		}
		clk.Advance(time.Second)
	}
}

// chainRoots counts the signing_keys rows with no predecessor (chain roots).
func chainRoots(t *testing.T, db *sql.DB) int {
	t.Helper()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM signing_keys WHERE rotated_from IS NULL`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// verifyChain walks the retained rotation chain: it must be contiguous, end at
// the active key, and every statement must be signed by a still-retained key
// (the whole point of pruning the root together with its statement, M6-001).
func verifyChain(t *testing.T, s *Signer, ctx context.Context) {
	t.Helper()
	trust, err := s.TrustRoot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	pubs := make(map[string]ed25519.PublicKey, len(trust))
	for _, k := range trust {
		raw, err := base64.StdEncoding.DecodeString(k.PublicKey)
		if err != nil || len(raw) != ed25519.PublicKeySize {
			t.Fatalf("trust root key %s: %v", k.KeyID, err)
		}
		pubs[k.KeyID] = ed25519.PublicKey(raw)
	}
	chain, err := s.RotationStatements(ctx)
	if err != nil {
		t.Fatal(err)
	}
	activeID, err := s.ActiveKeyID(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var prev string
	for i, st := range chain {
		var payload struct {
			NewKeyID string `json:"newKeyId"`
			PrevID   string `json:"previousKeyId"`
		}
		if err := json.Unmarshal(st.Statement, &payload); err != nil {
			t.Fatalf("statement %d: %v", i, err)
		}
		if i > 0 && payload.PrevID != prev {
			t.Fatalf("chain gap at %d: previousKeyId %s follows %s", i, payload.PrevID, prev)
		}
		pub, ok := pubs[payload.PrevID]
		if !ok {
			t.Fatalf("statement %d is signed by non-retained key %s", i, payload.PrevID)
		}
		sig, err := base64.StdEncoding.DecodeString(st.Signature)
		if err != nil || !ed25519.Verify(pub, st.Statement, sig) {
			t.Fatalf("statement %d: invalid signature (%v)", i, err)
		}
		if i == len(chain)-1 && payload.NewKeyID != activeID {
			t.Fatalf("chain ends at %s, want active key %s", payload.NewKeyID, activeID)
		}
		prev = payload.NewKeyID
	}
}

// TestTrustChainRetentionBoundaries covers M6-001 at the 31/32/33 rotation
// boundary around the 32-key wire cap.
func TestTrustChainRetentionBoundaries(t *testing.T) {
	db := newDB(t)
	clk := testutil.NewClock()
	s := NewSigner(db, t.TempDir()+"/keys", clk.Now)
	ctx := context.Background()
	rootID, _, err := s.EnsureKey(ctx)
	if err != nil {
		t.Fatal(err)
	}

	rotateTo(t, s, clk, ctx, 31)
	trust, err := s.TrustRoot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(trust) != 32 {
		t.Fatalf("after 31 rotations: %d keys, want 32 (at the cap, whole chain retained)", len(trust))
	}
	if chain, _ := s.RotationStatements(ctx); len(chain) != 31 {
		t.Fatalf("after 31 rotations: %d statements, want 31", len(chain))
	}
	verifyChain(t, s, ctx)

	// The 32nd rotation would create a 33rd key: the emitted wire window
	// slides forward and drops the original root; the DB row stays because
	// signed generations may still reference it.
	rotateTo(t, s, clk, ctx, 1)
	trust, err = s.TrustRoot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(trust) != 32 {
		t.Fatalf("after 32 rotations: %d keys, want 32 (window slides forward)", len(trust))
	}
	var dbKeys int
	if err := db.QueryRow(`SELECT COUNT(*) FROM signing_keys`).Scan(&dbKeys); err != nil {
		t.Fatal(err)
	}
	if dbKeys != 33 {
		t.Fatalf("after 32 rotations: %d rows in signing_keys, want 33 (older rows are retained)", dbKeys)
	}
	var newRoot string
	if err := db.QueryRow(`SELECT key_id FROM signing_keys WHERE rotated_from IS NULL`).Scan(&newRoot); err != nil {
		t.Fatal(err)
	}
	if newRoot != rootID {
		t.Fatalf("chain root = %s, want %s (no DB rows are deleted)", newRoot, rootID)
	}
	var windowRoot string // the oldest emitted key: the root's successor
	if err := db.QueryRow(`SELECT key_id FROM signing_keys WHERE rotated_from = ?`, rootID).Scan(&windowRoot); err != nil {
		t.Fatal(err)
	}
	if chainRoots(t, db) != 1 {
		t.Fatalf("chain roots = %d, want exactly 1", chainRoots(t, db))
	}
	for _, k := range trust {
		if k.KeyID == rootID {
			t.Fatal("root key outside the retained window still in the emitted trust root")
		}
	}
	if chain, _ := s.RotationStatements(ctx); len(chain) != 31 {
		t.Fatalf("after 32 rotations: %d statements, want 31 (window slides forward)", len(chain))
	}
	// The out-of-window statement file is kept on disk: retained releases may
	// still be signed by its keys.
	if _, err := os.Stat(filepath.Join(s.keysDir, "rotations", windowRoot+".json")); err != nil {
		t.Fatalf("statement file of the out-of-window root should be kept: %v", err)
	}
	if _, err := os.Stat(filepath.Join(s.keysDir, rootID+KeyFileSuffix)); err != nil {
		t.Fatalf("retired key file should be kept: %v", err)
	}
	verifyChain(t, s, ctx)

	// 33rd rotation: the window slides again; the second out-of-window key is
	// the previous window root.
	rotateTo(t, s, clk, ctx, 1)
	trust, err = s.TrustRoot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(trust) != 32 {
		t.Fatalf("after 33 rotations: %d keys, want 32", len(trust))
	}
	for _, k := range trust {
		if k.KeyID == rootID || k.KeyID == windowRoot {
			t.Fatalf("key %s outside the retained window still in the emitted trust root", k.KeyID)
		}
	}
	if chain, _ := s.RotationStatements(ctx); len(chain) != 31 {
		t.Fatalf("after 33 rotations: %d statements, want 31", len(chain))
	}
	verifyChain(t, s, ctx)
}

// TestSyncSchemaAtRetentionBoundaries validates real /device/sync payloads
// against device-sync.v1.json at the 31/32/33 rotation boundary (M6-001):
// the server must never emit a response that conforms to no client.
func TestSyncSchemaAtRetentionBoundaries(t *testing.T) {
	s := newDeployStack(t)
	s.devices()
	app := testAppUUID()
	insertApp(t, s.db, app, "com.example.bound")
	s.generation(app, []string{"watchos"}, "first", "one")
	if _, err := s.dep.Deploy(s.ctx, devWatch, app, 1, "test", false); err != nil {
		t.Fatal(err)
	}
	syncer := NewSync(s.db, s.store, s.signer, s.dep, s.objs, s.clk.Now)
	validate := func(label string) {
		t.Helper()
		payload, err := syncer.Sync(s.ctx, devWatch)
		if err != nil {
			t.Fatalf("%s: %v", label, err)
		}
		data, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		schema, err := loadDeviceSyncSchema(t)
		if err != nil {
			t.Fatal(err)
		}
		doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		if err := schema.Validate(doc); err != nil {
			t.Fatalf("%s: response violates device-sync.v1: %s\n%v", label, data, err)
		}
	}
	rotateTo(t, s.signer, s.clk, s.ctx, 31)
	validate("31 rotations")
	rotateTo(t, s.signer, s.clk, s.ctx, 1)
	validate("32 rotations")
	rotateTo(t, s.signer, s.clk, s.ctx, 1)
	validate("33 rotations")
}

// loadDeviceSyncSchema compiles protocol/schemas/device-sync.v1.json.
func loadDeviceSyncSchema(t *testing.T) (*jsonschema.Schema, error) {
	t.Helper()
	data, err := os.ReadFile("../../protocol/schemas/device-sync.v1.json")
	if err != nil {
		return nil, err
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	compiler := jsonschema.NewCompiler()
	compiler.AssertFormat()
	const schemaURL = "https://smush.local/schemas/device-sync.v1.json"
	if err := compiler.AddResource(schemaURL, doc); err != nil {
		return nil, err
	}
	return compiler.Compile(schemaURL)
}

// TestSyncRejectsOverCapState: server state that exceeds a wire cap must fail
// Sync with a typed error, never emit an invalid response (M6-001). The
// trustRoot/trustRotations caps are enforced structurally by the retention
// window in the signer (the backstop checkSyncCaps is covered by
// TestCheckSyncCapsUnit); grants and apps are contributor-controlled, so they
// are tested here at the Sync boundary.
func TestSyncRejectsOverCapState(t *testing.T) {
	t.Run("grants above 512", func(t *testing.T) {
		s := newDeployStack(t)
		s.devices()
		app := testAppUUID()
		insertApp(t, s.db, app, "com.example.grantcap")
		s.generation(app, []string{"watchos"}, "one", "a")
		if _, err := s.dep.Deploy(s.ctx, devWatch, app, 1, "test", false); err != nil {
			t.Fatal(err)
		}
		syncer := NewSync(s.db, s.store, s.signer, s.dep, s.objs, s.clk.Now)
		syncer.UseExtender(func(_ context.Context, _ string, resp map[string]any) error {
			grants := make([]map[string]string, 513)
			for i := range grants {
				grants[i] = map[string]string{"appId": app, "capability": "c", "decision": "allow"}
			}
			resp["grants"] = grants
			return nil
		})
		_, err := syncer.Sync(s.ctx, devWatch)
		mustCode(t, err, httpx.CodeInternal)
		if !strings.Contains(err.Error(), "grants") {
			t.Fatalf("error = %v, want grants cap error", err)
		}
	})
}

// TestChainCorruptionIsReported: a corrupt signing_keys table (a cycle or two
// active keys) must surface as a typed INTERNAL error from both emitters —
// never a silently truncated or forged chain (M6-001).
func TestChainCorruptionIsReported(t *testing.T) {
	t.Run("cycle", func(t *testing.T) {
		db := newDB(t)
		clk := testutil.NewClock()
		s := NewSigner(db, t.TempDir()+"/keys", clk.Now)
		ctx := context.Background()
		if _, _, err := s.EnsureKey(ctx); err != nil {
			t.Fatal(err)
		}
		rotateTo(t, s, clk, ctx, 2) // root <- retired <- active
		// Corrupt the root's predecessor pointer into the active key, closing a
		// cycle (foreign keys allow it: the key exists).
		if _, err := db.Exec(`UPDATE signing_keys SET rotated_from =
			(SELECT key_id FROM signing_keys WHERE status = 'active')
			WHERE rotated_from IS NULL`); err != nil {
			t.Fatal(err)
		}
		if _, err := s.TrustRoot(ctx); !isInternal(err) {
			t.Fatalf("TrustRoot = %v, want INTERNAL", err)
		}
		if _, err := s.RotationStatements(ctx); !isInternal(err) {
			t.Fatalf("RotationStatements = %v, want INTERNAL", err)
		}
	})

	t.Run("two active keys", func(t *testing.T) {
		db := newDB(t)
		clk := testutil.NewClock()
		s := NewSigner(db, t.TempDir()+"/keys", clk.Now)
		ctx := context.Background()
		if _, _, err := s.EnsureKey(ctx); err != nil {
			t.Fatal(err)
		}
		rotateTo(t, s, clk, ctx, 1)
		if _, err := db.Exec(`UPDATE signing_keys SET status = 'active' WHERE rotated_from IS NULL`); err != nil {
			t.Fatal(err)
		}
		if _, err := s.TrustRoot(ctx); !isInternal(err) {
			t.Fatalf("TrustRoot = %v, want INTERNAL", err)
		}
		if _, err := s.RotationStatements(ctx); !isInternal(err) {
			t.Fatalf("RotationStatements = %v, want INTERNAL", err)
		}
	})
}

func isInternal(err error) bool {
	if err == nil {
		return false
	}
	var p *httpx.Problem
	return errors.As(err, &p) && p.Code == httpx.CodeInternal
}

// TestCheckSyncCapsUnit checks every cap at limit-1 / limit / limit+1, which
// includes the trustRoot/trustRotations backstop caps.
func TestCheckSyncCapsUnit(t *testing.T) {
	cases := []struct {
		field string
		limit int
	}{
		{"trustRoot", 32},
		{"trustRotations", 32},
		{"apps", 2000},
		{"grants", 512},
	}
	for _, c := range cases {
		for _, n := range []int{c.limit - 1, c.limit, c.limit + 1} {
			resp := map[string]any{"protocol": 1, "grants": []any{}}
			values := make([]any, n)
			resp[c.field] = values
			err := checkSyncCaps(resp)
			if (n > c.limit) != (err != nil) {
				t.Errorf("%s with %d entries: err = %v, want error only above %d", c.field, n, err, c.limit)
			}
		}
	}
}
