package perf

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/api"
	"github.com/dbirks/smush/internal/auth"
	"github.com/dbirks/smush/internal/backend"
	"github.com/dbirks/smush/internal/backend/wasm"
	"github.com/dbirks/smush/internal/build"
	"github.com/dbirks/smush/internal/config"
	"github.com/dbirks/smush/internal/jobs"
	"github.com/dbirks/smush/internal/objects"
	"github.com/dbirks/smush/internal/store"
)

func report(t *testing.T, name string, values []time.Duration) {
	t.Helper()
	sort.Slice(values, func(i, j int) bool { return values[i] < values[j] })
	p := func(n int) time.Duration { return values[(len(values)*n+99)/100-1] }
	t.Logf("%s n=%d p50=%s p95=%s p99=%s", name, len(values), p(50), p(95), p(99))
}
func TestLoad(t *testing.T) {
	if os.Getenv("SMUSH_PERF") != "1" {
		t.Skip("set SMUSH_PERF=1 to run load measurements")
	}
	ctx := context.Background()
	paths, err := config.ResolvePaths(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s, err := api.New(ctx, api.Options{Paths: paths})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	db, err := store.Open(ctx, paths.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := store.FormatTime(time.Now())
	for i := 0; i < 50; i++ {
		id := fmt.Sprintf("app-%d", i)
		if _, err = db.Exec(`INSERT INTO apps(id,app_key,slug,display_name,status,created_at,updated_at) VALUES(?,?,?,?, 'active',?,?)`, id, id, id, id, now, now); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 10; i++ {
		id := fmt.Sprintf("device-%d", i)
		if _, err = db.Exec(`INSERT INTO devices(id,label,platform,jwk_thumbprint,public_jwk,runtime_version,status,created_at) VALUES(?,?, 'test',?, '{}','test','active',?)`, id, id, id, now); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = db.Exec(`INSERT INTO administrators(id,username,created_at,updated_at) VALUES('perf-admin','perf-admin',?,?)`, now, now); err != nil {
		t.Fatal(err)
	}
	cookie, _, err := auth.New(db, time.Now).MintSession(ctx, "perf-admin", []string{"dev"}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(s.Handler())
	defer ts.Close()
	q := jobs.NewQueue(db, time.Now)
	runner := &jobs.Runner{Queue: q, Concurrency: 5, Poll: time.Millisecond * 10}
	runner.Register("perf", func(context.Context, *jobs.Job) (json.RawMessage, error) { return json.RawMessage(`{"ok":true}`), nil })
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- runner.Run(runCtx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	// Keep five submitters active while HTTP and object samples are collected.
	var wg sync.WaitGroup
	var mu sync.Mutex
	var jobTimes []time.Duration
	errors := make(chan error, 5)
	for w := 0; w < 5; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				start := time.Now()
				j, _, err := q.Submit(ctx, jobs.SubmitRequest{AppID: "app-0", Type: "perf", IdempotencyKey: fmt.Sprintf("%d-%d", w, i)})
				if err != nil {
					errors <- err
					return
				}
				deadline := time.Now().Add(10 * time.Second)
				for {
					j, err = q.Get(ctx, "app-0", j.ID)
					if err != nil {
						errors <- err
						return
					}
					if j.State == jobs.StateSucceeded {
						break
					}
					if time.Now().After(deadline) {
						errors <- fmt.Errorf("job timeout: %s", j.State)
						return
					}
					time.Sleep(time.Millisecond)
				}
				mu.Lock()
				jobTimes = append(jobTimes, time.Since(start))
				mu.Unlock()
			}
		}(w)
	}
	for _, path := range []string{"/healthz", "/api/v1/auth/me"} {
		var samples []time.Duration
		for i := 0; i < 100; i++ {
			req, _ := http.NewRequest("GET", ts.URL+path, nil)
			if path != "/healthz" {
				req.AddCookie(&http.Cookie{Name: auth.SessionCookie, Value: cookie})
			}
			start := time.Now()
			resp, err := ts.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			_, err = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if err != nil || resp.StatusCode != 200 {
				t.Fatalf("%s status %d err %v", path, resp.StatusCode, err)
			}
			samples = append(samples, time.Since(start))
		}
		report(t, path, samples)
	}
	obj, err := objects.New(paths.ObjectsDir(), db, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	for _, size := range []int{64 << 10, 1 << 20} {
		data := bytes.Repeat([]byte("x"), size)
		var puts, gets []time.Duration
		for i := 0; i < 30; i++ {
			data[0] = byte(i)
			start := time.Now()
			hash, err := obj.PutBytes(ctx, data, "application/octet-stream")
			if err != nil {
				t.Fatal(err)
			}
			puts = append(puts, time.Since(start))
			start = time.Now()
			got, err := obj.ReadAll(ctx, hash, int64(size))
			if err != nil || !bytes.Equal(got, data) {
				t.Fatalf("object read: %v", err)
			}
			gets = append(gets, time.Since(start))
		}
		report(t, fmt.Sprintf("object put %d", size), puts)
		report(t, fmt.Sprintf("object get %d", size), gets)
	}
	wg.Wait()
	close(errors)
	for err := range errors {
		t.Error(err)
	}
	if len(jobTimes) > 0 {
		report(t, "job submit to success", jobTimes)
	}
	for _, name := range []string{"hello", "counter"} {
		p, err := build.LoadProject(filepath.Join("..", "..", "examples", name))
		if err != nil {
			t.Logf("build %s skipped: %v", name, err)
			continue
		}
		var samples []time.Duration
		for i := 0; i < 10; i++ {
			start := time.Now()
			_, err = build.Bundle(ctx, p, build.Options{Target: "preview"})
			if err != nil {
				t.Logf("build %s skipped: %v", name, err)
				break
			}
			samples = append(samples, time.Since(start))
		}
		if len(samples) > 0 {
			report(t, "build "+name, samples)
		}
	}
	d := wasm.New(wasm.Options{})
	bundle := []byte(`globalThis.__smushBackend={handle:()=>({status:200,body:{ok:true}})}`)
	start := time.Now()
	err = d.Prepare(ctx, "perf", 1, bundle)
	if err != nil {
		t.Fatalf("wasm prepare: %v", err)
	}
	t.Logf("wasm prepare (includes compile and fresh guest) %s", time.Since(start))
	if err = d.Start(ctx, "perf", 1); err != nil {
		t.Fatal(err)
	}
	var samples []time.Duration
	for i := 0; i < 30; i++ {
		start := time.Now()
		resp, err := d.Invoke(ctx, backend.Context{AppID: "perf", Generation: 1}, backend.Request{Method: "GET", Path: "/"})
		if err != nil || resp.Status != 200 {
			t.Fatalf("wasm invoke: %v", err)
		}
		samples = append(samples, time.Since(start))
	}
	report(t, "wasm invoke (fresh guest plus handler)", samples)
}

func BenchmarkHash64KiB(b *testing.B) {
	data := make([]byte, 64<<10)
	b.SetBytes(int64(len(data)))
	for i := 0; i < b.N; i++ {
		objects.Hash(data)
	}
}
