-- Permanent evidence, deliberately independent of app and device foreign keys.
CREATE TABLE grant_revocations (
  grant_id TEXT PRIMARY KEY,
  app_id TEXT NOT NULL,
  device_id TEXT,
  capability TEXT NOT NULL,
  decision TEXT NOT NULL,
  constraints TEXT NOT NULL,
  expires_at TEXT,
  revoked_at TEXT NOT NULL,
  revoked_by TEXT NOT NULL
);
CREATE INDEX grant_revocations_app ON grant_revocations(app_id, capability);
INSERT INTO grant_revocations
  SELECT id, app_id, device_id, capability, decision, constraints, expires_at, revoked_at, 'legacy'
  FROM grants WHERE revoked_at IS NOT NULL;
