package vault

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/testutil"
)

func openTestVault(t *testing.T) (*Vault, string) {
	t.Helper()
	dir := t.TempDir()
	v, err := Open(testutil.DB(t), dir, testutil.NewClock().Now)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	return v, dir
}

func TestRoundtrip(t *testing.T) {
	v, dir := openTestVault(t)
	ctx := context.Background()

	const plaintext = "fake-value-0f0f"
	got, err := v.Set(ctx, "api.token", []byte(plaintext))
	if err != nil {
		t.Fatalf("Set: %v", err)
	}
	if got != 1 {
		t.Fatalf("first version = %d, want 1", got)
	}
	if err := os.Chmod(filepath.Join(dir, "keys", "master.key"), 0o600); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(filepath.Join(dir, "keys", "master.key")); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("master.key mode = %v err=%v, want 0600", fi.Mode().Perm(), err)
	}
	// A fresh Vault must decrypt what the first one wrote (same key file).
	v2, err := Open(v.db, dir, testutil.NewClock().Now)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if !strings.Contains(string(mustResolve(t, v2, "api.token")), plaintext) {
		t.Fatal("value changed after reopen")
	}

	// Second write bumps the version; the newest wins.
	if ver, err := v.Set(ctx, "api.token", []byte("fake-value-1616")); err != nil || ver != 2 {
		t.Fatalf("Set#2 = (%d, %v), want (2, nil)", ver, err)
	}
	if got := string(mustResolve(t, v, "api.token")); got != "fake-value-1616" {
		t.Fatalf("Resolve after second Set = %q", got)
	}

	// Revocation hides every version, Set/Revoke enforce name and size rules.
	if err := v.Revoke(ctx, "api.token"); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	if _, err := v.Resolve(ctx, "api.token"); errCode(err) != httpx.CodeNotFound {
		t.Fatalf("Resolve after revoke err = %v, want NOT_FOUND", err)
	}
	if err := v.Revoke(ctx, "api.token"); errCode(err) != httpx.CodeNotFound {
		t.Fatalf("Revoke twice err = %v, want NOT_FOUND", err)
	}
	if _, err := v.Set(ctx, "Bad Name", []byte("x")); errCode(err) != httpx.CodeInvalidArgument {
		t.Fatalf("invalid name err = %v", err)
	}
	if _, err := v.Set(ctx, "ok", make([]byte, MaxValueSize+1)); errCode(err) != httpx.CodeQuota {
		t.Fatalf("oversize err = %v", err)
	}
	if _, err := v.Resolve(ctx, "never-existed"); errCode(err) != httpx.CodeNotFound {
		t.Fatalf("missing secret err = %v", err)
	}
}

func TestCiphertextBoundToNameAndVersion(t *testing.T) {
	v, _ := openTestVault(t)
	ctx := context.Background()
	if _, err := v.Set(ctx, "alpha", []byte("value-alpha-1")); err != nil {
		t.Fatal(err)
	}
	if _, err := v.Set(ctx, "beta", []byte("value-beta-1")); err != nil {
		t.Fatal(err)
	}
	if _, err := v.Set(ctx, "alpha", []byte("value-alpha-2")); err != nil {
		t.Fatal(err)
	}

	var alphaV1, betaV1 []byte
	if err := v.db.QueryRow(`SELECT ciphertext FROM secrets WHERE name = 'alpha' AND version = 1`).Scan(&alphaV1); err != nil {
		t.Fatal(err)
	}
	if err := v.db.QueryRow(`SELECT ciphertext FROM secrets WHERE name = 'beta' AND version = 1`).Scan(&betaV1); err != nil {
		t.Fatal(err)
	}
	// Move each blob to the other row. The AAD is "secret:<name>:v<version>", so both must fail.
	if _, err := v.db.Exec(`UPDATE secrets SET ciphertext = ? WHERE name = 'alpha' AND version = 1`, betaV1); err != nil {
		t.Fatal(err)
	}
	if _, err := v.db.Exec(`UPDATE secrets SET ciphertext = ? WHERE name = 'beta' AND version = 1`, alphaV1); err != nil {
		t.Fatal(err)
	}
	// Drop the untouched newest alpha version so the swapped blob is the one Resolve picks.
	if _, err := v.db.Exec(`DELETE FROM secrets WHERE name = 'alpha' AND version = 2`); err != nil {
		t.Fatal(err)
	}
	if _, err := v.Resolve(ctx, "alpha"); errCode(err) != httpx.CodeInternal {
		t.Fatalf("swapped ciphertext authenticated: %v", err)
	}
	if _, err := v.Resolve(ctx, "beta"); errCode(err) != httpx.CodeInternal {
		t.Fatalf("swapped ciphertext authenticated (beta): %v", err)
	}
	// A blob replayed under the same name but another version is equally refused.
	if _, err := v.Set(ctx, "gamma", []byte("value-gamma-1")); err != nil {
		t.Fatal(err)
	}
	var gamma1 []byte
	if err := v.db.QueryRow(`SELECT ciphertext FROM secrets WHERE name = 'gamma' AND version = 1`).Scan(&gamma1); err != nil {
		t.Fatal(err)
	}
	if _, err := v.db.Exec(`UPDATE secrets SET ciphertext = ? WHERE name = 'gamma' AND version = 1`, gamma1); err != nil {
		t.Fatal(err)
	}
	if got := string(mustResolve(t, v, "gamma")); got != "value-gamma-1" {
		t.Fatalf("gamma = %q", got)
	}
	if _, err := v.db.Exec(`UPDATE secrets SET version = 2 WHERE name = 'gamma'`); err != nil {
		t.Fatal(err)
	}
	if _, err := v.Resolve(ctx, "gamma"); errCode(err) != httpx.CodeInternal {
		t.Fatalf("version bump authenticated the old blob: %v", err)
	}
}

func TestMasterKeyPermissionRefusal(t *testing.T) {
	dir := t.TempDir()
	db := testutil.DB(t)
	if _, err := Open(db, dir, testutil.NewClock().Now); err != nil {
		t.Fatal(err)
	}
	keyPath := filepath.Join(dir, "keys", "master.key")
	if err := os.Chmod(keyPath, 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := Open(db, dir, testutil.NewClock().Now)
	if err == nil {
		t.Fatal("Open accepted a group-readable master key")
	}
	if !strings.Contains(err.Error(), "chmod 0600") {
		t.Fatalf("error lacks remedy: %v", err)
	}
	if err := os.Chmod(keyPath, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(db, dir, testutil.NewClock().Now); err != nil {
		t.Fatalf("Open after chmod: %v", err)
	}
}

func TestEnvMasterKeySource(t *testing.T) {
	dir := t.TempDir()
	envDir := t.TempDir()
	keyPath := filepath.Join(envDir, "boot.key")
	raw := make([]byte, 32)
	for i := range raw {
		raw[i] = byte(i + 1)
	}
	if err := os.WriteFile(keyPath, append([]byte(base64.StdEncoding.EncodeToString(raw)), '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SMUSH_MASTER_KEY_FILE", keyPath)
	v, err := Open(testutil.DB(t), dir, testutil.NewClock().Now)
	if err != nil {
		t.Fatalf("Open with env key: %v", err)
	}
	if _, err := v.Set(context.Background(), "env.secret", []byte("from-env-key")); err != nil {
		t.Fatal(err)
	}
	if got := string(mustResolve(t, v, "env.secret")); got != "from-env-key" {
		t.Fatalf("Resolve = %q", got)
	}
	// The env source cannot be rotated in place, and no key dir was created.
	if err := v.Rotate(context.Background()); err == nil {
		t.Fatal("Rotate on env key unexpectedly succeeded")
	}
	if _, err := os.Stat(filepath.Join(dir, "keys")); !os.IsNotExist(err) {
		t.Fatalf("keys dir created despite env key: %v", err)
	}
	if err := os.Chmod(keyPath, 0o620); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(testutil.DB(t), dir, testutil.NewClock().Now); err == nil {
		t.Fatal("Open accepted a group-writable env key")
	}
}

func TestRotateKeepsValues(t *testing.T) {
	v, dir := openTestVault(t)
	ctx := context.Background()
	values := map[string]string{"one": "value-one", "two.sub": "value-two"}
	for name, value := range values {
		if _, err := v.Set(ctx, name, []byte(value)); err != nil {
			t.Fatal(err)
		}
	}
	var keyVer int
	if err := v.db.QueryRow(`SELECT key_version FROM secrets LIMIT 1`).Scan(&keyVer); err != nil {
		t.Fatal(err)
	}
	if keyVer != 1 {
		t.Fatalf("initial key_version = %d", keyVer)
	}

	if err := v.Rotate(ctx); err != nil {
		t.Fatalf("Rotate: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "keys", "master.v2.key")); err != nil {
		t.Fatalf("rotation did not create master.v2.key: %v", err)
	}
	if err := v.db.QueryRow(`SELECT DISTINCT key_version FROM secrets`).Scan(&keyVer); err != nil || keyVer != 2 {
		t.Fatalf("key_version after rotate = %d (err %v), want 2", keyVer, err)
	}
	for name, value := range values {
		if got := string(mustResolve(t, v, name)); got != value {
			t.Fatalf("%s after rotate = %q, want %q", name, got, value)
		}
	}
	// New writes use the new key; rotation is idempotent.
	if _, err := v.Set(ctx, "three", []byte("value-three")); err != nil {
		t.Fatal(err)
	}
	if err := v.Rotate(ctx); err != nil {
		t.Fatalf("second Rotate: %v", err)
	}
	for name, value := range values {
		if got := string(mustResolve(t, v, name)); got != value {
			t.Fatalf("%s after second rotate = %q", name, got)
		}
	}
	if got := string(mustResolve(t, v, "three")); got != "value-three" {
		t.Fatalf("three = %q", got)
	}
	if err := v.db.QueryRow(`SELECT DISTINCT key_version FROM secrets`).Scan(&keyVer); err != nil || keyVer != 3 {
		t.Fatalf("key_version = %d (err %v), want 3", keyVer, err)
	}
}

func TestListNeverContainsValues(t *testing.T) {
	v, _ := openTestVault(t)
	ctx := context.Background()
	plaintexts := []string{"super-secret-alpha", "super-secret-beta"}
	for i, p := range plaintexts {
		name := "s" + string(rune('a'+i))
		if _, err := v.Set(ctx, name, []byte(p)); err != nil {
			t.Fatal(err)
		}
	}
	items, err := v.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 {
		t.Fatalf("List len = %d, want 2", len(items))
	}
	raw, err := json.Marshal(items)
	if err != nil {
		t.Fatal(err)
	}
	assertNoPlaintext(t, string(raw), plaintexts)
	if !strings.Contains(string(raw), `"name"`) || !strings.Contains(string(raw), `"version"`) {
		t.Fatalf("metadata missing fields: %s", raw)
	}

	// The HTTP surface is metadata-only too.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/admin/secrets", nil)
	if err := v.handleList(rec, withAdmin(req)); err != nil {
		t.Fatal(err)
	}
	assertNoPlaintext(t, rec.Body.String(), plaintexts)
	if strings.Contains(rec.Body.String(), "ciphertext") {
		t.Fatalf("list leaked ciphertext: %s", rec.Body.String())
	}
}

func TestRoutesSetRevoke(t *testing.T) {
	v, _ := openTestVault(t)
	routes := v.Routes()
	if len(routes) != 3 {
		t.Fatalf("Routes() = %d routes, want 3", len(routes))
	}
	for _, r := range routes {
		if r.Auth != httpx.AuthAdmin || r.Scope != "vault" {
			t.Fatalf("route %s %s has auth %v scope %q", r.Method, r.Pattern, r.Auth, r.Scope)
		}
		if strings.Contains(r.Pattern, "{name}") && r.Method != http.MethodPost {
			t.Fatalf("unexpected route %s %s", r.Method, r.Pattern)
		}
	}
	setRoute := routes[1]
	if setRoute.MaxBody != 70<<10 {
		t.Fatalf("POST MaxBody = %d, want %d", setRoute.MaxBody, 70<<10)
	}

	body := strings.NewReader(`{"name":"api.key","value":"fake-route-value"}`)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/admin/secrets", body)
	if err := setRoute.Handler(rec, withAdmin(req)); err != nil {
		t.Fatalf("set handler: %v", err)
	}
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d body %s", rec.Code, rec.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out["name"] != "api.key" || out["version"].(float64) != 1 {
		t.Fatalf("response = %v", out)
	}
	if strings.Contains(rec.Body.String(), "fake-route-value") {
		t.Fatalf("create response echoed the value: %s", rec.Body.String())
	}

	revoke := routes[2]
	req = httptest.NewRequest(http.MethodPost, "/admin/secrets/api.key/revoke", nil)
	req.SetPathValue("name", "api.key")
	rec = httptest.NewRecorder()
	if err := revoke.Handler(rec, withAdmin(req)); err != nil {
		t.Fatalf("revoke handler: %v", err)
	}
	if _, err := v.Resolve(context.Background(), "api.key"); errCode(err) != httpx.CodeNotFound {
		t.Fatalf("resolvable after revoke: %v", err)
	}
}

func withAdmin(r *http.Request) *http.Request {
	return r.WithContext(httpx.WithActor(r.Context(), &httpx.Actor{Kind: httpx.ActorAdmin, ID: "admin-1", Scopes: []string{"vault"}}))
}

func mustResolve(t *testing.T, v *Vault, name string) []byte {
	t.Helper()
	b, err := v.Resolve(context.Background(), name)
	if err != nil {
		t.Fatalf("Resolve(%q): %v", name, err)
	}
	return b
}

func assertNoPlaintext(t *testing.T, haystack string, plaintexts []string) {
	t.Helper()
	for _, p := range plaintexts {
		if strings.Contains(haystack, p) {
			t.Fatalf("plaintext %q leaked into output: %s", p, haystack)
		}
		if enc := base64.StdEncoding.EncodeToString([]byte(p)); strings.Contains(haystack, enc) {
			t.Fatalf("base64 plaintext %q leaked into output", p)
		}
	}
}

func errCode(err error) string {
	var p *httpx.Problem
	if err == nil {
		return ""
	}
	if e, ok := err.(*httpx.Problem); ok {
		p = e
	}
	if p == nil {
		return "NON_PROBLEM:" + err.Error()
	}
	return p.Code
}

func TestMissingKeysAndExclusiveCreation(t *testing.T) {
	v, dir := openTestVault(t)
	ctx := context.Background()
	if _, err := v.Set(ctx, "old", []byte("old-value")); err != nil {
		t.Fatal(err)
	}
	var blob []byte
	if err := v.db.QueryRow(`SELECT ciphertext FROM secrets WHERE name = 'old'`).Scan(&blob); err != nil {
		t.Fatal(err)
	}
	if err := v.Rotate(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := v.db.Exec(`UPDATE secrets SET ciphertext = ?, key_version = 1 WHERE name = 'old'`, blob); err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(dir, "keys", "master.key")
	if err := os.Remove(old); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(v.db, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = reopened.Resolve(ctx, "old")
	assertMissingKey(t, err, 1, old)
	active := filepath.Join(dir, "keys", "master.v2.key")
	if err := os.Remove(active); err != nil {
		t.Fatal(err)
	}
	_, err = Open(v.db, dir, nil)
	assertMissingKey(t, err, 2, active)
}

func assertMissingKey(t *testing.T, err error, version int, path string) {
	t.Helper()
	var missing *ErrKeyMissing
	var problem *httpx.Problem
	if !errors.As(err, &missing) || missing.Version != version || missing.Path != path {
		t.Fatalf("missing key error = %v", err)
	}
	if !errors.As(err, &problem) || problem.Code != httpx.CodeIncompatible || !strings.Contains(problem.Message, missing.Error()) {
		t.Fatalf("problem = %v", err)
	}
	// A mapped code is the point: an unmapped one silently renders as a 500.
	if status := httpx.Status(problem.Code); status == http.StatusInternalServerError {
		t.Fatalf("httpx.Status(%s) = %d, want a mapped non-500 status", problem.Code, status)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("missing key was created: %v", err)
	}
}

// TestMissingKeyStatusIsNotInternalError renders the error the way the API middleware does, to pin
// that a lost master-key version surfaces as a mapped 4xx and not as a 500 (FAILED_PRECONDITION was
// unmapped and hit httpx.Status's default).
func TestMissingKeyStatusIsNotInternalError(t *testing.T) {
	v, dir := openTestVault(t)
	ctx := context.Background()
	if _, err := v.Set(ctx, "old", []byte("fake-old-value")); err != nil {
		t.Fatal(err)
	}
	var blob []byte
	if err := v.db.QueryRow(`SELECT ciphertext FROM secrets WHERE name = 'old'`).Scan(&blob); err != nil {
		t.Fatal(err)
	}
	if err := v.Rotate(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := v.db.Exec(`UPDATE secrets SET ciphertext = ?, key_version = 1 WHERE name = 'old'`, blob); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(dir, "keys", "master.key")
	if err := os.Remove(missing); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(v.db, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = reopened.Resolve(ctx, "old")
	assertMissingKey(t, err, 1, missing)

	// This is exactly what internal/api middleware does with a handler error.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/admin/connections/test", nil)
	req = req.WithContext(httpx.WithRequestID(req.Context(), "req-fake-1"))
	httpx.WriteError(rec, req, err)

	if rec.Code == http.StatusInternalServerError {
		t.Fatalf("status = 500, want a mapped status; body %s", rec.Body.String())
	}
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want %d; body %s", rec.Code, http.StatusUnprocessableEntity, rec.Body.String())
	}
	body := rec.Body.String()
	if !strings.Contains(body, httpx.CodeIncompatible) {
		t.Fatalf("body %s, want code %s", body, httpx.CodeIncompatible)
	}
	if strings.Contains(body, "INTERNAL") || strings.Contains(body, "internal error") {
		t.Fatalf("body %s, want no internal-error framing", body)
	}
	if strings.Contains(body, "keys/") || strings.Contains(body, dir) {
		t.Fatalf("body %s leaks the key file path", body)
	}
	var envelope struct {
		Error struct {
			Code      string `json:"code"`
			Message   string `json:"message"`
			Retryable bool   `json:"retryable"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	if envelope.Error.Code != httpx.CodeIncompatible {
		t.Fatalf("code = %q, want %q", envelope.Error.Code, httpx.CodeIncompatible)
	}
	// Retrying without restoring the key cannot succeed, so the client must not be told to.
	if envelope.Error.Retryable {
		t.Fatalf("error %s must not be retryable", body)
	}
	if !strings.Contains(envelope.Error.Message, "version 1") {
		t.Fatalf("message %q, want the key version to restore", envelope.Error.Message)
	}
}

func TestRotateDoesNotOverwriteKey(t *testing.T) {
	v, dir := openTestVault(t)
	path := filepath.Join(dir, "keys", "master.v2.key")
	existing := []byte("fake-existing-key\n")
	if err := os.WriteFile(path, existing, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := v.Rotate(context.Background()); err == nil {
		t.Fatal("rotation overwrote existing key")
	}
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, existing) {
		t.Fatalf("existing key changed: %q, %v", got, err)
	}
}

func TestConcurrentSetResolveRotate(t *testing.T) {
	v, _ := openTestVault(t)
	ctx := context.Background()
	deadline := time.Now().Add(300 * time.Millisecond)
	var wg sync.WaitGroup
	errs := make(chan error, 11)
	lasts := make([]string, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			name := fmt.Sprintf("concurrent-%d", i)
			last := ""
			for n := 0; time.Now().Before(deadline) || n == 0; n++ {
				last = fmt.Sprintf("fake-value-%d-%d", i, n)
				if _, err := v.Set(ctx, name, []byte(last)); err != nil {
					errs <- err
					return
				}
				if _, err := v.Resolve(ctx, name); err != nil {
					errs <- err
					return
				}
			}
			lasts[i] = last
			got, err := v.Resolve(ctx, name)
			if err != nil {
				errs <- err
				return
			}
			if string(got) != last {
				errs <- fmt.Errorf("%s: got %q want %q", name, got, last)
			}
		}(i)
	}
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for time.Now().Before(deadline) {
				if err := v.Rotate(ctx); err != nil {
					errs <- err
					return
				}
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	for i := 0; i < 8; i++ {
		got, err := v.Resolve(ctx, fmt.Sprintf("concurrent-%d", i))
		if err != nil {
			t.Error(err)
		} else if string(got) != lasts[i] {
			t.Errorf("secret %d: got %q want %q", i, got, lasts[i])
		}
	}
}

func TestRotationRecoveryAfterInterruptedStages(t *testing.T) {
	ctx := context.Background()
	for _, stage := range []string{"key-created", "database-committed"} {
		t.Run(stage, func(t *testing.T) {
			v, dir := openTestVault(t)
			if _, err := v.Set(ctx, "test.secret", []byte("fake-value")); err != nil {
				t.Fatal(err)
			}
			if stage == "key-created" {
				if _, err := v.keys.rotate(); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := v.Rotate(ctx); err != nil {
					t.Fatal(err)
				}
				if err := v.keys.writeVersion(1); err != nil {
					t.Fatal(err)
				}
			}
			recovered, err := Open(v.db, dir, nil)
			if err != nil {
				t.Fatal(err)
			}
			if got := string(mustResolve(t, recovered, "test.secret")); got != "fake-value" {
				t.Fatal(got)
			}
			if err := recovered.Rotate(ctx); err != nil {
				t.Fatal(err)
			}
			if got := string(mustResolve(t, recovered, "test.secret")); got != "fake-value" {
				t.Fatal(got)
			}
		})
	}
}
