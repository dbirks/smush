package idempotency

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/testutil"
)

func TestReplayConcurrentConflictAndExpiry(t *testing.T) {
	db := testutil.DB(t)
	clock := testutil.NewClock()
	var calls atomic.Int32
	run := func(body string) (*httptest.ResponseRecorder, error) {
		r := httptest.NewRequest("POST", "/route", strings.NewReader(body))
		r.Header.Set("Idempotency-Key", "key")
		r = r.WithContext(httpx.WithActor(r.Context(), &httpx.Actor{Kind: httpx.ActorDevice, ID: "device"}))
		w := httptest.NewRecorder()
		err := Execute(db, clock.Now, w, r, "/route", func(w http.ResponseWriter, r *http.Request) error {
			calls.Add(1)
			return httpx.WriteJSON(w, 201, map[string]string{"value": "ok"})
		})
		return w, err
	}
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w, err := run("body")
			if err != nil || w.Code != 201 || w.Body.String() != "{\"value\":\"ok\"}\n" {
				t.Errorf("response %v %d %s", err, w.Code, w.Body.String())
			}
		}()
	}
	wg.Wait()
	if calls.Load() != 1 {
		t.Fatalf("calls %d", calls.Load())
	}
	_, err := run("different")
	if p, ok := err.(*httpx.Problem); !ok || p.Code != httpx.CodeConflict {
		t.Fatalf("conflict: %v", err)
	}
	clock.Advance(24 * time.Hour)
	if _, err := run("different"); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 {
		t.Fatalf("calls after expiry %d", calls.Load())
	}
}
