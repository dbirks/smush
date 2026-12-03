CREATE TABLE idempotency_receipts (
    actor_kind TEXT NOT NULL,
    actor_id TEXT NOT NULL,
    route TEXT NOT NULL,
    key TEXT NOT NULL,
    body_sha256 TEXT NOT NULL,
    status INTEGER NOT NULL,
    response BLOB NOT NULL,
    created_at INTEGER NOT NULL,
    UNIQUE(actor_kind, actor_id, route, key)
);
