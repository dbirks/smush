package wasm

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/dbirks/smush/internal/httpx"
)

// validBundle and invalidBundle are the minimal shapes the driver cares about:
// one parses, one cannot.
const (
	validBundle   = `globalThis.__smushBackend = { handle: async (req, ctx) => ({ status: 200, body: {} }) };`
	invalidBundle = `(() => {`
)

func withFreshCompileCache(t *testing.T) {
	t.Helper()
	compileBytecode.reset()
	t.Cleanup(compileBytecode.reset)
}

// prepareEntry returns the stored prepared record for an app generation.
func prepareEntry(t *testing.T, d *Driver, appID string, gen int64) *prepared {
	t.Helper()
	d.mu.RLock()
	defer d.mu.RUnlock()
	p := d.prepared[prepKey(appID, gen)]
	if p == nil {
		t.Fatalf("generation %s/%d not prepared", appID, gen)
	}
	return p
}

func TestCompileCacheValidatedOncePerBundle(t *testing.T) {
	withFreshCompileCache(t)
	ctx := context.Background()
	d := New(Options{})

	before := CompileCacheStats()
	if err := d.Validate(ctx, []byte(validBundle)); err != nil {
		t.Fatalf("first validate: %v", err)
	}
	after := CompileCacheStats()
	if after.Misses-before.Misses != 1 || after.Hits-before.Hits != 0 {
		t.Fatalf("first validate: hits+%d misses+%d, want +0/+1",
			after.Hits-before.Hits, after.Misses-before.Misses)
	}
	if after.Entries-before.Entries != 1 || after.Bytes <= 0 {
		t.Fatalf("entry not stored: entries+%d bytes+%d", after.Entries-before.Entries, after.Bytes-before.Bytes)
	}

	// A validate of the same bytes must not touch the guest at all: the miss
	// counter is the observable proof (a miss creates a guest).
	if err := d.Validate(ctx, []byte(validBundle)); err != nil {
		t.Fatalf("second validate: %v", err)
	}
	after2 := CompileCacheStats()
	if after2.Hits-after.Hits != 1 || after2.Misses-after.Misses != 0 {
		t.Fatalf("second validate: hits+%d misses+%d, want +1/+0",
			after2.Hits-after.Hits, after2.Misses-after.Misses)
	}

	// A different bundle is a fresh compile, not a false hit.
	if err := d.Validate(ctx, []byte(strings.Replace(validBundle, "200", "201", 1))); err != nil {
		t.Fatalf("other bundle validate: %v", err)
	}
	after3 := CompileCacheStats()
	if after3.Misses-after2.Misses != 1 || after3.Hits-after2.Hits != 0 {
		t.Fatalf("other bundle: hits+%d misses+%d, want +0/+1",
			after3.Hits-after2.Hits, after3.Misses-after2.Misses)
	}
}

// TestPrepareCompilesOnce covers the second Prepare bug: Prepare used to run
// Validate (one compile) and then compile again in a second guest.
func TestPrepareCompilesOnce(t *testing.T) {
	withFreshCompileCache(t)
	ctx := context.Background()
	d := New(Options{})

	if err := d.Prepare(ctx, "app-a", 1, []byte(validBundle)); err != nil {
		t.Fatalf("prepare: %v", err)
	}
	s := CompileCacheStats()
	if s.Misses != 1 || s.Hits != 0 {
		t.Fatalf("prepare compiled %d times (misses=%d hits=%d), want exactly one compile", s.Misses+s.Hits, s.Misses, s.Hits)
	}
	first := prepareEntry(t, d, "app-a", 1)
	if len(first.bytecode) == 0 || !bytes.Equal(first.source, []byte(validBundle)) {
		t.Fatalf("prepared record incomplete: %d bytecode bytes, source %q", len(first.bytecode), first.source)
	}

	// Re-preparing the same bytes for another generation (what a restart does
	// from disk) reuses the cached bytecode instead of re-parsing.
	if err := d.Prepare(ctx, "app-a", 2, []byte(validBundle)); err != nil {
		t.Fatalf("second prepare: %v", err)
	}
	second := prepareEntry(t, d, "app-a", 2)
	if !bytes.Equal(first.bytecode, second.bytecode) {
		t.Fatal("re-prepared bytecode differs")
	}
	s2 := CompileCacheStats()
	if s2.Hits != 1 || s2.Misses != 1 {
		t.Fatalf("second prepare: hits=%d misses=%d, want 1/1", s2.Hits, s2.Misses)
	}

	// The cached bundle still executes: the guest is what enforces budgets, not
	// the compile path.
	if err := d.Start(ctx, "app-a", 2); err != nil {
		t.Fatalf("start: %v", err)
	}
	if err := d.Health(ctx, "app-a", 2); err != nil {
		t.Fatalf("health after cached prepare: %v", err)
	}
}

// TestCompileCacheReusedAcrossDrivers is the restart case: a new Driver (a new
// api.Server in the same process) does not re-parse bundles this process already
// validated.
func TestCompileCacheReusedAcrossDrivers(t *testing.T) {
	withFreshCompileCache(t)
	ctx := context.Background()
	d1 := New(Options{})
	if err := d1.Prepare(ctx, "app-1", 1, []byte(validBundle)); err != nil {
		t.Fatalf("driver 1 prepare: %v", err)
	}
	d2 := New(Options{})
	if err := d2.Prepare(ctx, "app-2", 1, []byte(validBundle)); err != nil {
		t.Fatalf("driver 2 prepare: %v", err)
	}
	s := CompileCacheStats()
	if s.Hits != 1 || s.Misses != 1 {
		t.Fatalf("cross-driver: hits=%d misses=%d, want 1/1", s.Hits, s.Misses)
	}
	if p := prepareEntry(t, d2, "app-2", 1); !bytes.Equal(p.bytecode, prepareEntry(t, d1, "app-1", 1).bytecode) {
		t.Fatal("second driver did not reuse the cached bytecode")
	}
}

// TestCompileCacheNeverCachesFailure is the safety case: a hit must mean
// "this exact source compiled", never "some bundle with this hash existed".
func TestCompileCacheNeverCachesFailure(t *testing.T) {
	withFreshCompileCache(t)
	ctx := context.Background()
	d := New(Options{})

	for i := range 2 {
		err := d.Validate(ctx, []byte(invalidBundle))
		p := new(httpx.Problem)
		if !errors.As(err, &p) {
			t.Fatalf("validate %d: err %v, want *httpx.Problem", i, err)
		}
		if p.Code != httpx.CodeInvalidArgument {
			t.Fatalf("validate %d: code %v, want INVALID_ARGUMENT", i, p.Code)
		}
		s := CompileCacheStats()
		if s.Entries != 0 || s.Bytes != 0 {
			t.Fatalf("validate %d cached a failure: %+v", i, s)
		}
	}
	// The invalid bundle must stay invalid, and must not poison the valid one.
	if err := d.Prepare(ctx, "app-bad", 1, []byte(invalidBundle)); err == nil {
		t.Fatal("prepare accepted an unparsable bundle")
	}
	if err := d.Validate(ctx, []byte(validBundle)); err != nil {
		t.Fatalf("valid bundle after failures: %v", err)
	}
}

func TestCompileCacheEmptyBundle(t *testing.T) {
	withFreshCompileCache(t)
	d := New(Options{})
	if err := d.Validate(context.Background(), nil); err == nil {
		t.Fatal("empty bundle validated")
	}
	if s := CompileCacheStats(); s.Entries != 0 || s.Misses != 0 {
		t.Fatalf("empty bundle touched the cache: %+v", s)
	}
}

// TestCompileCacheBounded keeps the host memory promise: bounds hold and the
// least recently used entries are the ones dropped.
func TestCompileCacheBounded(t *testing.T) {
	withFreshCompileCache(t)
	c := compileBytecode
	bc := bytes.Repeat([]byte{0xAB}, 1<<20) // 1 MiB, i.e. 8+ entries blow the byte bound
	for i := range compileCacheMaxEntries + 8 {
		c.put(compileCacheKey{engine: "e", bundle: fmt.Sprintf("%064d", i)}, bc)
	}
	s := CompileCacheStats()
	if s.Entries > compileCacheMaxEntries {
		t.Fatalf("entries %d exceeds cap %d", s.Entries, compileCacheMaxEntries)
	}
	if s.Bytes > compileCacheMaxBytes {
		t.Fatalf("cached bytes %d exceeds cap %d", s.Bytes, compileCacheMaxBytes)
	}
	if s.Evicted == 0 {
		t.Fatal("nothing was evicted despite exceeding the bounds")
	}
	// The oldest entry is gone, the newest is not.
	if _, ok := c.get(compileCacheKey{engine: "e", bundle: strings.Repeat("0", 63) + "0"}); ok {
		t.Fatal("oldest entry survived eviction")
	}
	newest := fmt.Sprintf("%064d", compileCacheMaxEntries+7)
	if _, ok := c.get(compileCacheKey{engine: "e", bundle: newest}); !ok {
		t.Fatal("newest entry was evicted")
	}
}

// TestCompileCacheIgnoresOversized keeps a single huge deploy from flushing the
// cache.
func TestCompileCacheIgnoresOversized(t *testing.T) {
	withFreshCompileCache(t)
	c := compileBytecode
	c.put(compileCacheKey{engine: "e", bundle: "big"}, bytes.Repeat([]byte{1}, compileCacheMaxBundleBytes+1))
	if s := CompileCacheStats(); s.Entries != 0 || s.Evicted != 0 {
		t.Fatalf("oversized entry stored or evicted: %+v", s)
	}
}

// TestCompileCacheKeyedByEngine proves bytecode is never reused across engines.
func TestCompileCacheKeyedByEngine(t *testing.T) {
	withFreshCompileCache(t)
	c := compileBytecode
	const engineA, engineB = "engine-a", "engine-b"
	key := compileCacheKey{engine: engineA, bundle: "same"}
	c.put(key, []byte{1, 2, 3})
	if _, ok := c.get(compileCacheKey{engine: engineB, bundle: "same"}); ok {
		t.Fatal("bytecode reused across engine ids")
	}
	if _, ok := c.get(key); !ok {
		t.Fatal("entry vanished for its own engine id")
	}
}

// TestEngineCacheIDStable: the engine key component is a stable, non-empty
// string, and reports the pinned module hash when the module is readable.
func TestEngineCacheIDStable(t *testing.T) {
	a, err := engineCacheID()
	if err != nil {
		t.Fatalf("engineCacheID: %v", err)
	}
	b, _ := engineCacheID()
	if a == "" || a != b {
		t.Fatalf("engineCacheID unstable: %q vs %q", a, b)
	}
	if fp, err := engineModuleFingerprint(); err == nil && fp.sha256hex != "" && a != fp.sha256hex {
		t.Fatalf("engineCacheID %q != module fingerprint %q", a, fp.sha256hex)
	}
}
