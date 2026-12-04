package wasm_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/dbirks/smush/internal/backend"
	"github.com/dbirks/smush/internal/httpx"
)

func TestInvokeJobs(t *testing.T) {
	ctx := context.Background()
	limits := backend.DefaultLimits()
	limits.MaxResponseBytes = 64
	d := newDriver(t, limits)
	bundle := []byte(`globalThis.__smushBackend = {jobs: {
   result: (input, ctx) => ({input, job: ctx.job}),
   async: async (input, ctx) => { await ctx.db.set("stored", input); return await ctx.db.get("stored"); },
   thrown: () => { throw new Error("oops"); },
   permanent: () => { throw {retryable:false}; },
   large: () => "x".repeat(100),
   empty: () => undefined
 }};`)
	if err := d.Validate(ctx, bundle); err != nil {
		t.Fatal(err)
	}
	if err := d.Prepare(ctx, "app", 7, bundle); err != nil {
		t.Fatal(err)
	}
	if err := d.Start(ctx, "app", 7); err != nil {
		t.Fatal(err)
	}
	db := newMemDB()
	invokeJob := func(typ string) (json.RawMessage, error) {
		return d.InvokeJob(ctx, bctx("app", 7, db), backend.JobRequest{ID: "j", Type: typ, Attempt: 2, Payload: json.RawMessage(`{"x":1}`)})
	}
	for _, tc := range []struct{ kind, want string }{{"result", `{"input":{"x":1},"job":{"id":"j","type":"result","attempt":2}}`}, {"async", `{"x":1}`}, {"empty", `null`}} {
		got, err := invokeJob(tc.kind)
		if err != nil || string(got) != tc.want {
			t.Fatalf("%s: %s %v", tc.kind, got, err)
		}
	}
	if got, ok, _ := db.Get(ctx, "stored"); !ok || string(got) != `{"x":1}` {
		t.Fatalf("db: %s %v", got, ok)
	}
	for _, tc := range []struct {
		kind  string
		code  string
		retry bool
	}{{"thrown", httpx.CodeInternal, true}, {"permanent", httpx.CodeInternal, false}, {"large", httpx.CodeQuota, false}, {"missing", httpx.CodeUnavailable, false}} {
		_, err := invokeJob(tc.kind)
		p := problemFrom(t, err)
		if p.Code != tc.code || p.Retryable != tc.retry {
			t.Fatalf("%s: %+v", tc.kind, p)
		}
	}
}
