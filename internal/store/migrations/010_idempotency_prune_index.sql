-- idempotency.Prune deletes settled receipts with
--   WHERE state = 'done' AND created_at <= ?
-- and abandoned attempts with
--   WHERE state = 'in_progress' AND COALESCE(NULLIF(started_at, 0), created_at) <= ?
-- The table carried no index beyond its UNIQUE(actor_kind, actor_id, route, key),
-- so every sweep scanned the whole receipt table. State is the equality column of
-- both deletes and created_at is the range column of the settled delete (and the
-- reservation timestamp of rows whose started_at is 0), so the index below lets
-- the periodic sweeper seek to the matching prefix and stop at the cutoff.
CREATE INDEX idempotency_receipts_prune ON idempotency_receipts(state, created_at);
