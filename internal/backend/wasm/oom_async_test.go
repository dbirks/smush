package wasm

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/fastschema/qjs"
)

func TestOOMFlagAcrossGuestResults(t *testing.T) {
	for _, tc := range []struct {
		name, code string
		oom        bool
	}{
		{"caught", `try { new ArrayBuffer(100 * 1024 * 1024) } catch (e) { "caught" }`, true},
		{"detached", `(async () => { Promise.resolve().then(() => new ArrayBuffer(100 * 1024 * 1024)); await 0; return "ok" })()`, true},
		{"forged", `throw new Error("out of memory")`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			g, err := newGuestUnreported(ctx, guestConfig{denyDir: t.TempDir(), memoryBytes: 8 << 20})
			if err != nil {
				t.Fatal(err)
			}
			defer g.close()
			v, err := g.eval(tc.name, tc.code)
			g.freeSafe(v)
			if err == nil || errors.Is(err, qjs.ErrOutOfMemory) != tc.oom {
				t.Fatalf("error = %v, want OOM=%v", err, tc.oom)
			}
			if !tc.oom && strings.Contains(classifyGuestError("guest", err, g.memLimit).Message, "sandbox out of memory") {
				t.Fatalf("forged OOM: %v", err)
			}
		})
	}
}

func TestAsyncAfterAwaitOutOfMemory(t *testing.T) {
	if fmt.Sprintf("%x", sha256.Sum256(embeddedEngine)) == "8960746aea02b53eb6d4719abbf29723975e11f216233571933ad9d53cf8aebf" {
		t.Skip("needs engine patch 02 (rebuilt qjs.wasm)")
	}
	warmEngine(guestConfig{denyDir: t.TempDir(), memoryBytes: 8 << 20})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	g, err := newGuestUnreported(ctx, guestConfig{denyDir: t.TempDir(), memoryBytes: 8 << 20})
	if err != nil {
		t.Fatal(err)
	}
	defer g.close()
	v, err := g.eval("async-oom", `(async () => { await 0; return new ArrayBuffer(100 * 1024 * 1024) })()`)
	g.freeSafe(v)
	if !errors.Is(err, qjs.ErrOutOfMemory) {
		t.Fatalf("error = %v, want OOM", err)
	}
}
