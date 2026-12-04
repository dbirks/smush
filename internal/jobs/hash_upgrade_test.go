package jobs

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/dbirks/smush/internal/httpx"
	"github.com/dbirks/smush/internal/testutil"
)

func TestLegacyHashUpgradeReplay(t *testing.T) {
	db := testutil.DB(t)
	clock := testutil.NewClock()
	q := NewQueue(db, clock.Now)
	insertApp(t, db, "app-a")
	hash, _, err := hashPayload(json.RawMessage(`{"a":1}`))
	if err != nil {
		t.Fatal(err)
	}
	now := fmtTime(clock.Now())
	_, err = db.Exec(`INSERT INTO jobs (id, app_id, device_id, type, idempotency_key, payload_hash, payload_json, state, attempt, max_attempts, timeout_ms, scheduled_at, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, 0, ?, ?, ?, ?, ?)`, "legacy-job", "app-a", "dev-1", "research", "key", hash, `{"a":1}`, "queued", DefaultMaxAttempts, DefaultTimeoutMs, now, now, now)
	if err != nil {
		t.Fatal(err)
	}
	req := SubmitRequest{AppID: "app-a", DeviceID: "dev-1", Type: "research", IdempotencyKey: "key", Payload: json.RawMessage(`{ "a": 1 }`)}
	job, created, err := q.Submit(context.Background(), req)
	if err != nil || created || job == nil || job.ID != "legacy-job" {
		t.Fatalf("replay: job=%+v created=%v err=%v", job, created, err)
	}
	req.TimeoutMs = DefaultTimeoutMs + 1
	if _, _, err = q.Submit(context.Background(), req); codeOf(err) != httpx.CodeConflict {
		t.Fatalf("timeout conflict: %v", err)
	}
	req.TimeoutMs = 0
	req.MaxAttempts = DefaultMaxAttempts + 1
	if _, _, err = q.Submit(context.Background(), req); codeOf(err) != httpx.CodeConflict {
		t.Fatalf("attempts conflict: %v", err)
	}
	req.MaxAttempts = 0
	later := clock.Now().Add(time.Minute)
	req.ScheduledAt = &later
	if _, _, err = q.Submit(context.Background(), req); codeOf(err) != httpx.CodeConflict {
		t.Fatalf("schedule conflict: %v", err)
	}
	req.ScheduledAt = nil
	req.Payload = json.RawMessage(`{"a":2}`)
	if _, _, err = q.Submit(context.Background(), req); codeOf(err) != httpx.CodeConflict {
		t.Fatalf("payload conflict: %v", err)
	}
	req.Payload = json.RawMessage(`{"a":1}`)
	req.Type = "other"
	if _, _, err = q.Submit(context.Background(), req); codeOf(err) != httpx.CodeConflict {
		t.Fatalf("type conflict: %v", err)
	}
	req.Type = "research"
	req.Generation = 7
	if _, _, err = q.Submit(context.Background(), req); codeOf(err) != httpx.CodeConflict {
		t.Fatalf("generation conflict: %v", err)
	}
	req.Generation = 0
	req.SafeToRetry = true
	if _, _, err = q.Submit(context.Background(), req); codeOf(err) != httpx.CodeConflict {
		t.Fatalf("safeToRetry conflict: %v", err)
	}
	req.SafeToRetry = false
	if job, created, err = q.Submit(context.Background(), req); err != nil || created || job == nil || job.ID != "legacy-job" {
		t.Fatalf("replay after conflicts: job=%+v created=%v err=%v", job, created, err)
	}
}
