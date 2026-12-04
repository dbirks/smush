-- Switch pairing_attempts from per-nanosecond timestamps to fixed 1-minute Unix
-- buckets so row count stays bounded by the rate window (RR14-001).
CREATE TABLE pairing_attempts_new (
  bucket INTEGER PRIMARY KEY,
  attempts INTEGER NOT NULL
);
INSERT INTO pairing_attempts_new (bucket, attempts)
SELECT attempted_at / 60000000000, SUM(attempts)
FROM pairing_attempts
GROUP BY attempted_at / 60000000000;
DROP TABLE pairing_attempts;
ALTER TABLE pairing_attempts_new RENAME TO pairing_attempts;
