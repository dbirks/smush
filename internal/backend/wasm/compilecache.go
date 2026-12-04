package wasm

import (
	"container/list"
	"crypto/sha256"
	"encoding/hex"
	"sync"
)

// Bundle bytecode compile cache (BE-02).
//
// Two distinct "compiles" happen here and only one of them is ours to cache:
//
//   - The engine: fastschema/qjs keeps the wazero-compiled qjs.wasm in a
//     package-level global behind a mutex plus a wazero CompilationCache
//     (qjs runtime.go createGlobalCompiledModule), so every qjs.New in the
//     process reuses that one compiled module. There is nothing for Smush to
//     add there — wazero exposes no accessor for the global and the cache is
//     already process-wide. warmEngine (guest.go) moves that one-off compile
//     off the first caller's deadline.
//   - The bundle: qjs Compile parses the backend source and produces QuickJS
//     bytecode. Until now Validate and Prepare repeated that on every call —
//     and Prepare paid for it twice, because it called Validate and then
//     compiled again in a second guest. This cache removes the repeat: the
//     bytecode for a bundle is derived from the exact source bytes and the
//     exact engine bytes, so re-preparing a generation (server restart, the
//     testserver restart hook, a re-deploy of identical bytes, a prepare
//     following a validate) becomes a map lookup instead of a parse.
//
// Safety properties:
//
//   - Only successful, compile-only runs are cached. Nothing executed, so a
//     cached entry never blesses behaviour — it blesses syntax only, and a
//     bundle that failed to parse is never cached, so a hit can never turn an
//     invalid bundle valid.
//   - The key covers the full bundle bytes (SHA-256), so any edit to a bundle
//     recompiles. The engine component of the key makes the cache correct even
//     if a future build ever swapped the embedded module inside one process:
//     QuickJS bytecode is engine-specific.
//   - Cached bytecode is inert data; it only ever runs inside a fresh guest
//     under the caller's own memory/CPU/wall budgets (see Invoke).
//   - Entries and bytes are bounded, with LRU eviction, so churn of large
//     bundles cannot grow host memory without limit.
//
// The cache is process-wide (not per Driver) so it survives an in-process
// api.Server restart, which is exactly what the native test restart hook and
// a `smush serve` hot reload need.

const (
	// compileCacheMaxBytes bounds the total cached bytecode across all bundles.
	compileCacheMaxBytes = 8 << 20
	// compileCacheMaxEntries bounds how many bundles are remembered.
	compileCacheMaxEntries = 64
	// compileCacheMaxBundleBytes declines to remember the compile result of a
	// bundle so large that caching it would evict everything useful. Backend
	// bundles are capped at 10 MiB by the manager (defaultMaxBundleBytes);
	// anything near that size is not worth an LRU slot.
	compileCacheMaxBundleBytes = 4 << 20
)

// compileCacheKey identifies one (engine, bundle source) compile result.
type compileCacheKey struct {
	engine string // sha256 of the engine module bytes (see engineCacheID)
	bundle string // sha256 of the bundle bytes, hex
}

// cacheEntry is one remembered compile result.
type cacheEntry struct {
	key      compileCacheKey
	bytecode []byte
}

// compileCache is a bounded LRU of successful bundle compiles.
type compileCache struct {
	mu      sync.Mutex
	byKey   map[compileCacheKey]*list.Element
	order   *list.List // front = most recently used
	bytes   int
	hits    int
	misses  int
	evicted int
}

func newCompileCache() *compileCache {
	return &compileCache{byKey: map[compileCacheKey]*list.Element{}, order: list.New()}
}

// compileBytecode is the process-wide bundle compile cache.
var compileBytecode = newCompileCache()

// get returns cached bytecode and marks the entry most recently used.
func (c *compileCache) get(k compileCacheKey) ([]byte, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.byKey[k]; ok {
		c.order.MoveToFront(el)
		c.hits++
		return el.Value.(*cacheEntry).bytecode, true
	}
	c.misses++
	return nil, false
}

// put remembers a successful compile, evicting least-recently-used entries to
// stay inside both bounds.
func (c *compileCache) put(k compileCacheKey, bytecode []byte) {
	if len(k.bundle) == 0 || len(bytecode) == 0 {
		return
	}
	if len(bytecode) > compileCacheMaxBundleBytes {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.byKey[k]; ok {
		old := el.Value.(*cacheEntry)
		c.bytes += len(bytecode) - len(old.bytecode)
		old.bytecode = bytecode
		c.order.MoveToFront(el)
	} else {
		el := c.order.PushFront(&cacheEntry{key: k, bytecode: bytecode})
		c.byKey[k] = el
		c.bytes += len(bytecode)
	}
	for c.order.Len() > compileCacheMaxEntries || c.bytes > compileCacheMaxBytes {
		el := c.order.Back()
		if el == nil {
			break
		}
		e := c.order.Remove(el).(*cacheEntry)
		delete(c.byKey, e.key)
		c.bytes -= len(e.bytecode)
		c.evicted++
	}
}

// reset drops every entry (tests only).
func (c *compileCache) reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.byKey = map[compileCacheKey]*list.Element{}
	c.order = list.New()
	c.bytes = 0
	c.hits = 0
	c.misses = 0
	c.evicted = 0
}

// CacheStats reports the compile cache state. It is a diagnostic surface: the
// testserver uses it to prove its warm-up actually populated the cache, and it
// is cheap enough to log from an admin endpoint later.
type CacheStats struct {
	Hits    int
	Misses  int
	Entries int
	Bytes   int
	Evicted int
}

// CompileCacheStats returns the process-wide backend bytecode cache counters.
func CompileCacheStats() CacheStats {
	c := compileBytecode
	c.mu.Lock()
	defer c.mu.Unlock()
	return CacheStats{Hits: c.hits, Misses: c.misses, Entries: c.order.Len(), Bytes: c.bytes, Evicted: c.evicted}
}

// bundleHash is the cache key component for the bundle bytes.
func bundleHash(bundle []byte) string {
	sum := sha256.Sum256(bundle)
	return hex.EncodeToString(sum[:])
}

// engineCacheID is the cache key component for the engine. The engine module
// bytes are fixed for a process, so this is a once-computed constant; it is in
// the key so a cache that ever outlives an engine swap cannot serve bytecode
// from the wrong engine. If the module bytes cannot be located on disk (the
// pin report already warns about that), the dependency version is used, which
// is still constant for the process.
var engineCacheID = sync.OnceValues(func() (string, error) {
	if fp, err := engineModuleFingerprint(); err == nil && fp.sha256hex != "" {
		return fp.sha256hex, nil
	}
	return engineDepModule + "@" + engineDepVersion(), nil
})
