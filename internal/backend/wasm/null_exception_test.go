package wasm

import (
	"context"
	"strings"
	"testing"

	"github.com/dbirks/smush/internal/httpx"
)

func TestThrowNullIsGuestError(t *testing.T) {
	g, err := newGuestUnreported(context.Background(), guestConfig{denyDir: t.TempDir(), memoryBytes: 8 << 20})
	if err != nil {
		t.Fatal(err)
	}
	defer g.close()
	v, err := g.eval("throw-null", `throw null`)
	g.freeSafe(v)
	if err == nil {
		t.Fatal("throw null succeeded")
	}
	p := classifyGuestFault("throw-null", err.Error(), g.memLimit)
	if p.Code != httpx.CodeInternal || strings.Contains(p.Message, "out of memory") {
		t.Fatalf("throw null classified as %+v", p)
	}
}

func TestOOMCannotBeCaughtByGuest(t *testing.T) {
	g, err := newGuestUnreported(context.Background(), guestConfig{denyDir: t.TempDir(), memoryBytes: 8 << 20})
	if err != nil {
		t.Fatal(err)
	}
	defer g.close()
	v, err := g.eval("caught-oom", `try { new ArrayBuffer(100 * 1024 * 1024) } catch (e) { throw new Error("ordinary replacement") }`)
	g.freeSafe(v)
	if err == nil || strings.Contains(err.Error(), "ordinary replacement") {
		t.Fatalf("engine unexpectedly caught OOM: %v", err)
	}
}

func TestOOMFlagStaysStickyOnNextEval(t *testing.T) {
	g, err := newGuestUnreported(context.Background(), guestConfig{denyDir: t.TempDir(), memoryBytes: 8 << 20})
	if err != nil {
		t.Fatal(err)
	}
	defer g.close()
	v, err := g.eval("oom", `new ArrayBuffer(100 * 1024 * 1024)`)
	g.freeSafe(v)
	if err == nil {
		t.Fatal("OOM succeeded")
	}
	v, err = g.eval("throw-null-after-oom", `throw null`)
	g.freeSafe(v)
	if err == nil || !strings.Contains(err.Error(), "out of memory") {
		t.Fatalf("throw null after OOM: %v", err)
	}
}

func TestNormalErrorAfterSuccessfulEval(t *testing.T) {
	g, err := newGuestUnreported(context.Background(), guestConfig{denyDir: t.TempDir(), memoryBytes: 8 << 20})
	if err != nil {
		t.Fatal(err)
	}
	defer g.close()
	v, err := g.eval("success", `1 + 1`)
	g.freeSafe(v)
	if err != nil {
		t.Fatal(err)
	}
	v, err = g.eval("normal-error", `throw new Error("ordinary failure")`)
	g.freeSafe(v)
	if err == nil || !strings.Contains(err.Error(), "ordinary failure") || strings.Contains(err.Error(), "out of memory") {
		t.Fatalf("ordinary error: %v", err)
	}
}
