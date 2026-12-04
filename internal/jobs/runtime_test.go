package jobs

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/httpx"
)

func TestDeclaredJobSubmitAndReplay(t *testing.T) {
	q := newLiveQueue(t)
	insertApp(t, q.db, "app-a")
	kinds := map[string]bool{"research": true}
	generation := int64(9)
	mux := http.NewServeMux()
	deps := testRouteDeps()
	deps.Resolve = func(context.Context, string, *httpx.Actor) (int64, map[string]bool, error) {
		return generation, kinds, nil
	}
	for _, rt := range Routes(q, deps) {
		handler := rt.Handler
		mux.HandleFunc(rt.Method+" "+rt.Pattern, func(w http.ResponseWriter, r *http.Request) {
			if err := handler(w, r); err != nil {
				httpx.WriteError(w, r, err)
			}
		})
	}
	call := func(body string) (int, string) {
		return do(t, mux, apiCall{method: "POST", path: "/apps/app-a/jobs", actor: deviceActor, body: body})
	}
	body := `{"type":"research","idempotencyKey":"key","payload":{}}`
	code, result := call(body)
	if code != 201 {
		t.Fatalf("%d %s", code, result)
	}
	id := decodeJob(t, result)["id"].(string)
	job, err := q.Get(context.Background(), "app-a", id)
	if err != nil || job.Generation != 9 || !job.SafeToRetry {
		t.Fatalf("job=%+v err=%v", job, err)
	}
	delete(kinds, "research")
	code, result = call(body)
	if code != 200 || decodeJob(t, result)["id"] != id {
		t.Fatalf("replay: %d %s", code, result)
	}
	code, _ = call(`{"type":"nope","idempotencyKey":"other"}`)
	if code != 400 {
		t.Fatalf("undeclared: %d", code)
	}
	generation = 0
	code, _ = call(`{"type":"research","idempotencyKey":"new"}`)
	if code != 503 {
		t.Fatalf("no backend: %d", code)
	}
}

func TestRowRetryPolicy(t *testing.T) {
	for _, safe := range []bool{true, false} {
		t.Run(map[bool]string{true: "safe", false: "unsafe"}[safe], func(t *testing.T) {
			q := newLiveQueue(t)
			insertApp(t, q.db, "app-a")
			job, _, err := q.Submit(context.Background(), SubmitRequest{AppID: "app-a", Type: "research", IdempotencyKey: "key", SafeToRetry: safe})
			if err != nil {
				t.Fatal(err)
			}
			got, err := q.Claim(context.Background(), "a", 1, time.Second)
			if err != nil || len(got) != 1 {
				t.Fatalf("claim: %v %v", got, err)
			}
			_, err = q.db.Exec(`UPDATE jobs SET lease_expires_at = '2000-01-01T00:00:00.000000Z' WHERE id = ?`, job.ID)
			if err != nil {
				t.Fatal(err)
			}
			got, err = q.Claim(context.Background(), "b", 1, time.Second)
			if err != nil {
				t.Fatal(err)
			}
			if safe && len(got) != 1 {
				t.Fatalf("safe claim: %v", got)
			}
			if !safe {
				if len(got) != 0 {
					t.Fatal(got)
				}
				job, err = q.Get(context.Background(), "app-a", job.ID)
				if err != nil || job.State != StateUnknownOutcome {
					t.Fatalf("%+v %v", job, err)
				}
			}
		})
	}
}

func TestAppKindIgnoresRegisteredHandlerAndPolicy(t *testing.T) {
	ctx := context.Background()
	q, clock := newQueue(t)
	insertApp(t, q.db, "app-a")
	q.RegisterKind("research", KindPolicy{SafeToRetry: true})
	r := newRunner(q, "worker", time.Second)
	registered := false
	fallback := false
	r.Register("research", func(context.Context, *Job) (json.RawMessage, error) {
		registered = true
		return nil, nil
	})
	r.Fallback = func(context.Context, *Job) (json.RawMessage, error) {
		fallback = true
		return nil, &httpx.Problem{Code: httpx.CodeInternal, Retryable: true}
	}
	makeJob := func(key string) *Job {
		return mustSubmit(t, q, "app-a", "dev-1", "research", key, `{}`, func(req *SubmitRequest) { req.Generation = 1 })
	}
	failed := makeJob("failed")
	claimed, err := q.Claim(ctx, "worker", 1, time.Second)
	if err != nil || len(claimed) != 1 {
		t.Fatalf("claim: %v %v", claimed, err)
	}
	r.execute(ctx, &claimed[0], time.Second)
	if registered || !fallback || get(t, q, "app-a", failed.ID).State != StateUnknownOutcome {
		t.Fatal("app dispatch or failure policy used registered kind")
	}
	expired := makeJob("expired")
	claimed, err = q.Claim(ctx, "worker", 1, time.Second)
	if err != nil || len(claimed) != 1 {
		t.Fatalf("claim: %v %v", claimed, err)
	}
	clock.Advance(2 * time.Second)
	claimed, err = q.Claim(ctx, "other", 1, time.Second)
	if err != nil || len(claimed) != 0 || get(t, q, "app-a", expired.ID).State != StateUnknownOutcome {
		t.Fatalf("expired claim: %v %v", claimed, err)
	}
}
