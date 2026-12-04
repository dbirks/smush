-- M5-001: crash-safe idempotency. A receipt now records whether the upstream
-- call has been dispatched for its key (in_progress) or whether the response
-- has been stored (done). Rows created by 004_idempotency always hold a
-- stored response, so they default to done. started_at is the dispatch time
-- of the in-progress attempt (diagnostics).
ALTER TABLE idempotency_receipts ADD COLUMN state TEXT NOT NULL DEFAULT 'done' CHECK (state IN ('in_progress', 'done'));
ALTER TABLE idempotency_receipts ADD COLUMN started_at INTEGER NOT NULL DEFAULT 0;
