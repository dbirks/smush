-- Aggregate attempts at each clock instant, including rejected attempts.
CREATE TABLE pairing_attempts (
  attempted_at INTEGER PRIMARY KEY,
  attempts INTEGER NOT NULL
);
