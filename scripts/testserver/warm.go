package main

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/dbirks/smush/internal/backend/wasm"
)

// Why this file exists.
//
// The first QuickJS guest of a process pays a one-off compile of the embedded
// qjs.wasm (wazero). fastschema/qjs caches that compiled module per process, so
// the cost is charged exactly once — to whichever request happens to create the
// first guest, inside that request's own deadline. Apple run 47329646572 charged
// it to a backend validate on a loaded macOS runner and the 30 s compileBudget
// fired (HTTP 504 TIMEOUT "validate exceeded wall-time budget") while the same
// test took 17.2 s in a green run.
//
// scripts/testserver gates the client run on the descriptor file, so everything
// before writeDescriptor is free CI time: warm the engine there instead of
// letting a native test pay for it. compileBudget is deliberately NOT raised —
// it is a production safety limit, not a CI knob.
//
// Since RR16-001 the API runs in a CHILD OS process that the supervisor can kill
// and re-execute, so every child — the first one and every one after a restart —
// warms its own process-global caches at startup before it reports ready (see
// child.go / runChild). No client request can ever be the first guest of a process.
const (
	// warmBudget bounds the pre-descriptor warm-up. No client is waiting on it,
	// so it is longer than the driver's compileBudget on purpose.
	warmBudget = 2 * time.Minute

	// warmAppID is a throwaway key. Nothing is served or recorded for it: the
	// replay app's DB rows and the /__testserver/counters totals that the native
	// tests assert on stay exactly as the fixture left them.
	warmAppID = "com.smush.testserver.warmup"
)

// warmBundle is a syntactically representative backend (same IIFE shape the real
// bundles use) so the warm-up compiles a non-trivial source.
const warmBundle = `globalThis.__smushBackend = { handle: async (req, ctx) => ({ status: 200, body: { warm: true } }) };`

// warmBackend drives the same wasm entry point a deploy uses: Prepare (validate +
// compile the bundle, which forces the engine compile and the load-time engine
// identity probe), then Start+Health (which instantiates and evaluates a guest).
// The driver instance is throwaway, but the caches it warms — the process-global
// wazero compiled module and the process-global bundle bytecode cache — are the
// ones internal/api's driver will use.
func warmBackend() (time.Duration, error) {
	ctx, cancel := context.WithTimeout(context.Background(), warmBudget)
	defer cancel()
	t0 := time.Now()
	d := wasm.New(wasm.Options{})
	if err := d.Prepare(ctx, warmAppID, 1, []byte(warmBundle)); err != nil {
		return time.Since(t0), fmt.Errorf("warm backend prepare: %w", err)
	}
	if err := d.Start(ctx, warmAppID, 1); err != nil {
		return time.Since(t0), fmt.Errorf("warm backend start: %w", err)
	}
	if err := d.Health(ctx, warmAppID, 1); err != nil {
		return time.Since(t0), fmt.Errorf("warm backend health: %w", err)
	}
	return time.Since(t0), nil
}

// warmBackendLogged warms and reports the cost. Called by every API child process
// at startup, before the ready file is published: each child is a fresh OS process
// whose caches are empty, and the first guest of a process must not be a client
// request.
func warmBackendLogged(phase string) error {
	before := wasm.CompileCacheStats()
	d, err := warmBackend()
	if err != nil {
		return err
	}
	after := wasm.CompileCacheStats()
	source := "compiled"
	if after.Hits > before.Hits {
		source = "compile cache hit"
	}
	log.Printf("testserver: backend engine warm (%s) in %s (%s; cache entries=%d bytes=%d evicted=%d)",
		phase, d.Round(time.Millisecond), source, after.Entries, after.Bytes, after.Evicted)
	return nil
}
