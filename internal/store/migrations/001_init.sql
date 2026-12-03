-- Smush control database, initial schema. Metadata only: app data lives in per-app namespaces.
-- Times are TEXT RFC 3339 UTC ("2026-12-03T00:00:00Z"). IDs are UUIDv7 TEXT. Booleans are INTEGER 0/1.
-- Never edit this file after it is committed; add NNN_<pkg>_<what>.sql instead.

CREATE TABLE servers (
  id                TEXT PRIMARY KEY,           -- stable server UUID (single row)
  protocol_version  INTEGER NOT NULL,
  created_at        TEXT NOT NULL
);

-- auth ---------------------------------------------------------------------
CREATE TABLE administrators (
  id             TEXT PRIMARY KEY,
  username       TEXT NOT NULL UNIQUE,
  password_hash  TEXT,                          -- Argon2id PHC string; NULL until remote login configured
  created_at     TEXT NOT NULL,
  updated_at     TEXT NOT NULL
);

CREATE TABLE admin_sessions (
  id_hash        TEXT PRIMARY KEY,              -- sha256 hex of the session cookie value
  admin_id       TEXT NOT NULL REFERENCES administrators(id) ON DELETE CASCADE,
  csrf_token     TEXT NOT NULL,
  scopes         TEXT NOT NULL,                 -- JSON array
  created_at     TEXT NOT NULL,
  expires_at     TEXT NOT NULL,
  last_seen_at   TEXT NOT NULL
);

CREATE TABLE admin_tokens (                     -- CLI / agent tokens and the one-time bootstrap token
  id             TEXT PRIMARY KEY,
  token_hash     TEXT NOT NULL UNIQUE,          -- sha256 hex
  admin_id       TEXT REFERENCES administrators(id) ON DELETE CASCADE,
  kind           TEXT NOT NULL CHECK (kind IN ('bootstrap','cli')),
  label          TEXT NOT NULL,
  scopes         TEXT NOT NULL,                 -- JSON array
  app_ids        TEXT NOT NULL DEFAULT '[]',    -- JSON array; empty = all apps
  created_at     TEXT NOT NULL,
  expires_at     TEXT,
  used_at        TEXT,
  revoked_at     TEXT
);

-- pairing ------------------------------------------------------------------
CREATE TABLE enrollments (
  id                 TEXT PRIMARY KEY,
  device_code_hash   TEXT NOT NULL UNIQUE,      -- sha256 hex of opaque device code (>=128 bits)
  phrase_hash        TEXT NOT NULL,             -- sha256 hex of normalized phrase
  public_jwk         TEXT NOT NULL,             -- device P-256 public JWK (JSON)
  jwk_thumbprint     TEXT NOT NULL,             -- RFC 7638 base64url
  label              TEXT NOT NULL,
  platform           TEXT NOT NULL CHECK (platform IN ('watchos','ios','android','preview','test')),
  runtime_version    TEXT NOT NULL,
  client_ip          TEXT,
  state              TEXT NOT NULL CHECK (state IN ('pending','approved','denied','redeemed','expired')),
  device_id          TEXT,                      -- set when approved
  created_at         TEXT NOT NULL,
  expires_at         TEXT NOT NULL,
  decided_at         TEXT,
  decided_by         TEXT,
  last_poll_at       TEXT
);
CREATE INDEX enrollments_phrase ON enrollments(phrase_hash, state);

-- devices ------------------------------------------------------------------
CREATE TABLE devices (
  id               TEXT PRIMARY KEY,
  label            TEXT NOT NULL,
  platform         TEXT NOT NULL,
  jwk_thumbprint   TEXT NOT NULL UNIQUE,
  public_jwk       TEXT NOT NULL,
  runtime_version  TEXT NOT NULL,
  features         TEXT NOT NULL DEFAULT '{}',  -- JSON runtime feature report
  status           TEXT NOT NULL CHECK (status IN ('active','revoked')),
  created_at       TEXT NOT NULL,
  last_seen_at     TEXT,
  revoked_at       TEXT
);

CREATE TABLE device_tokens (
  id             TEXT PRIMARY KEY,
  device_id      TEXT NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
  kind           TEXT NOT NULL CHECK (kind IN ('access','refresh')),
  token_hash     TEXT NOT NULL UNIQUE,
  family_id      TEXT NOT NULL,                 -- refresh rotation family (reuse detection)
  jwk_thumbprint TEXT NOT NULL,
  created_at     TEXT NOT NULL,
  expires_at     TEXT NOT NULL,
  used_at        TEXT,
  revoked_at     TEXT
);
CREATE INDEX device_tokens_family ON device_tokens(family_id);

CREATE TABLE dpop_jti (
  jti         TEXT PRIMARY KEY,
  seen_at     TEXT NOT NULL,
  expires_at  TEXT NOT NULL
);

-- apps, generations, deployments --------------------------------------------
CREATE TABLE apps (
  id            TEXT PRIMARY KEY,               -- UUID
  app_key       TEXT NOT NULL UNIQUE,           -- reverse-DNS id from smush.toml, e.g. com.example.idea-inbox
  slug          TEXT NOT NULL UNIQUE,
  display_name  TEXT NOT NULL,
  project_path  TEXT,                           -- registered local source path (admin-set, never from remote request)
  is_launcher   INTEGER NOT NULL DEFAULT 0,
  status        TEXT NOT NULL CHECK (status IN ('active','archived')),
  created_at    TEXT NOT NULL,
  updated_at    TEXT NOT NULL
);

CREATE TABLE signing_keys (
  key_id         TEXT PRIMARY KEY,              -- base64url sha256 of public key, first 16 bytes
  public_key     TEXT NOT NULL,                 -- base64 Ed25519 public key
  private_ref    TEXT NOT NULL,                 -- path (relative to data dir) of the key file, 0600
  status         TEXT NOT NULL CHECK (status IN ('active','retired')),
  created_at     TEXT NOT NULL,
  rotated_from   TEXT
);

CREATE TABLE generations (
  id                 TEXT PRIMARY KEY,
  app_id             TEXT NOT NULL REFERENCES apps(id) ON DELETE CASCADE,
  generation         INTEGER NOT NULL,
  parent_generation  INTEGER,
  manifest_json      TEXT NOT NULL,             -- canonical (JCS) unsigned manifest
  manifest_hash      TEXT NOT NULL,             -- sha256:<hex> of manifest_json bytes
  signature          TEXT NOT NULL,             -- base64 Ed25519 detached signature
  key_id             TEXT NOT NULL REFERENCES signing_keys(key_id),
  source_object      TEXT,                      -- sha256:<hex> of source archive (tar), optional
  bundle_object      TEXT NOT NULL,
  backend_object     TEXT,
  created_by         TEXT NOT NULL,
  pinned             INTEGER NOT NULL DEFAULT 0,
  created_at         TEXT NOT NULL,
  UNIQUE (app_id, generation)
);

CREATE TABLE deployments (
  id                   TEXT PRIMARY KEY,
  device_id            TEXT NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
  app_id               TEXT NOT NULL REFERENCES apps(id) ON DELETE CASCADE,
  sequence             INTEGER NOT NULL,        -- monotonically increasing per (device, app)
  desired_generation   INTEGER NOT NULL,
  observed_generation  INTEGER,
  status               TEXT NOT NULL CHECK (status IN ('queued','downloading','blocked','activating','healthy','failed','rolled_back')),
  detail               TEXT,
  is_rollback          INTEGER NOT NULL DEFAULT 0,
  created_by           TEXT NOT NULL,
  created_at           TEXT NOT NULL,
  updated_at           TEXT NOT NULL,
  UNIQUE (device_id, app_id, sequence)
);

-- permissions ---------------------------------------------------------------
CREATE TABLE grants (
  id           TEXT PRIMARY KEY,
  app_id       TEXT NOT NULL REFERENCES apps(id) ON DELETE CASCADE,
  device_id    TEXT REFERENCES devices(id) ON DELETE CASCADE,  -- NULL = all devices
  capability   TEXT NOT NULL,                  -- grant id from the capability registry
  decision     TEXT NOT NULL CHECK (decision IN ('allow','deny')),
  constraints  TEXT NOT NULL DEFAULT '{}',     -- JSON {maxRate, maxBytes, ...}
  expires_at   TEXT,
  created_by   TEXT NOT NULL,
  created_at   TEXT NOT NULL,
  revoked_at   TEXT
);
CREATE INDEX grants_lookup ON grants(app_id, capability);

-- vault and connections -----------------------------------------------------
CREATE TABLE secrets (
  id           TEXT PRIMARY KEY,
  name         TEXT NOT NULL,
  version      INTEGER NOT NULL,
  ciphertext   BLOB NOT NULL,                   -- AEAD(nonce || ct)
  key_version  INTEGER NOT NULL,
  created_at   TEXT NOT NULL,
  revoked_at   TEXT,
  UNIQUE (name, version)
);

CREATE TABLE connections (
  id             TEXT PRIMARY KEY,
  alias          TEXT NOT NULL UNIQUE,
  origin         TEXT NOT NULL,                 -- normalized scheme://host[:port]
  path_prefixes  TEXT NOT NULL,                 -- JSON array
  methods        TEXT NOT NULL,                 -- JSON array
  secret_name    TEXT,                          -- vault secret name, optional
  inject         TEXT NOT NULL DEFAULT '{}',    -- JSON {"header":"Authorization","format":"Bearer {secret}"}
  allow_private  INTEGER NOT NULL DEFAULT 0,    -- admin opt-in for LAN targets
  allowed_cidrs  TEXT NOT NULL DEFAULT '[]',
  max_bytes      INTEGER NOT NULL DEFAULT 1048576,
  timeout_ms     INTEGER NOT NULL DEFAULT 10000,
  app_ids        TEXT NOT NULL DEFAULT '[]',    -- JSON array of app ids allowed
  created_at     TEXT NOT NULL,
  updated_at     TEXT NOT NULL
);

CREATE TABLE providers (
  id            TEXT PRIMARY KEY,
  alias         TEXT NOT NULL UNIQUE,
  kind          TEXT NOT NULL CHECK (kind IN ('llm','stt')),
  driver        TEXT NOT NULL CHECK (driver IN ('openai','fake')),
  base_url      TEXT,
  model         TEXT NOT NULL,
  secret_name   TEXT,
  options       TEXT NOT NULL DEFAULT '{}',
  created_at    TEXT NOT NULL,
  updated_at    TEXT NOT NULL
);

CREATE TABLE app_configs (
  id            TEXT PRIMARY KEY,
  app_id        TEXT NOT NULL REFERENCES apps(id) ON DELETE CASCADE,
  device_id     TEXT REFERENCES devices(id) ON DELETE CASCADE,  -- NULL = app-level values
  version       INTEGER NOT NULL,
  values_json   TEXT NOT NULL,
  created_by    TEXT NOT NULL,
  created_at    TEXT NOT NULL
);
CREATE INDEX app_configs_lookup ON app_configs(app_id, device_id, version);

-- jobs and backends ---------------------------------------------------------
CREATE TABLE jobs (
  id               TEXT PRIMARY KEY,
  app_id           TEXT NOT NULL REFERENCES apps(id) ON DELETE CASCADE,
  device_id        TEXT,
  generation       INTEGER,
  type             TEXT NOT NULL,
  idempotency_key  TEXT NOT NULL,
  payload_hash     TEXT NOT NULL,               -- sha256 of canonical payload (conflict detection)
  payload_json     TEXT NOT NULL,
  state            TEXT NOT NULL CHECK (state IN ('queued','running','succeeded','failed','cancel_requested','cancelled','unknown_outcome')),
  attempt          INTEGER NOT NULL DEFAULT 0,
  max_attempts     INTEGER NOT NULL DEFAULT 3,
  timeout_ms       INTEGER NOT NULL DEFAULT 60000,
  lease_owner      TEXT,
  lease_expires_at TEXT,
  scheduled_at     TEXT NOT NULL,
  result_json      TEXT,
  result_object    TEXT,
  error_json       TEXT,
  created_at       TEXT NOT NULL,
  updated_at       TEXT NOT NULL,
  finished_at      TEXT,
  UNIQUE (app_id, device_id, idempotency_key)
);
CREATE INDEX jobs_claim ON jobs(state, scheduled_at);

CREATE TABLE app_backends (
  id           TEXT PRIMARY KEY,
  app_id       TEXT NOT NULL REFERENCES apps(id) ON DELETE CASCADE,
  generation   INTEGER NOT NULL,
  driver       TEXT NOT NULL CHECK (driver IN ('none','external','wasm-js','oci')),
  health       TEXT NOT NULL DEFAULT 'unknown',
  config_json  TEXT NOT NULL DEFAULT '{}',
  active       INTEGER NOT NULL DEFAULT 0,
  created_at   TEXT NOT NULL,
  updated_at   TEXT NOT NULL,
  UNIQUE (app_id, generation)
);

-- objects, snapshots, audit, debug -------------------------------------------
CREATE TABLE objects (
  hash        TEXT PRIMARY KEY,                -- sha256:<hex>
  size        INTEGER NOT NULL,
  media_type  TEXT NOT NULL,
  refcount    INTEGER NOT NULL DEFAULT 0,
  created_at  TEXT NOT NULL,
  last_ref_at TEXT
);

CREATE TABLE snapshots (
  id            TEXT PRIMARY KEY,
  app_id        TEXT REFERENCES apps(id) ON DELETE SET NULL,
  kind          TEXT NOT NULL CHECK (kind IN ('config','data','full')),
  object_hash   TEXT NOT NULL,
  consistency   TEXT NOT NULL,                  -- 'transactional' | 'crash-consistent' | 'unsupported'
  manifest_json TEXT NOT NULL,
  pinned        INTEGER NOT NULL DEFAULT 0,
  created_by    TEXT NOT NULL,
  created_at    TEXT NOT NULL
);

CREATE TABLE audit_events (
  seq         INTEGER PRIMARY KEY AUTOINCREMENT,
  at          TEXT NOT NULL,
  actor_kind  TEXT NOT NULL,
  actor_id    TEXT,
  action      TEXT NOT NULL,                    -- e.g. device.approve, deploy.create, grant.deny
  target      TEXT,
  outcome     TEXT NOT NULL CHECK (outcome IN ('ok','denied','error')),
  context     TEXT NOT NULL DEFAULT '{}',       -- redacted JSON
  request_id  TEXT
);
CREATE TRIGGER audit_events_no_update BEFORE UPDATE ON audit_events BEGIN SELECT RAISE(ABORT, 'audit_events is append-only'); END;
CREATE TRIGGER audit_events_no_delete BEFORE DELETE ON audit_events BEGIN SELECT RAISE(ABORT, 'audit_events is append-only'); END;

CREATE TABLE debug_sessions (
  id          TEXT PRIMARY KEY,
  device_id   TEXT REFERENCES devices(id) ON DELETE CASCADE,
  app_id      TEXT NOT NULL REFERENCES apps(id) ON DELETE CASCADE,
  status      TEXT NOT NULL CHECK (status IN ('pending','active','expired','revoked')),
  approved_by TEXT,
  created_at  TEXT NOT NULL,
  expires_at  TEXT NOT NULL
);

CREATE TABLE preview_sessions (
  id          TEXT PRIMARY KEY,
  app_id      TEXT NOT NULL REFERENCES apps(id) ON DELETE CASCADE,
  generation  INTEGER NOT NULL,
  profile     TEXT NOT NULL CHECK (profile IN ('watch','iphone','android')),
  status      TEXT NOT NULL CHECK (status IN ('active','closed')),
  created_at  TEXT NOT NULL,
  expires_at  TEXT NOT NULL
);

CREATE TABLE debug_commands (                  -- relay for preview + device debug sessions (W-03)
  id           TEXT PRIMARY KEY,
  session_id   TEXT NOT NULL,                   -- preview_sessions.id or debug_sessions.id
  command      TEXT NOT NULL,                   -- snapshot|tap|input|scroll|wait|screenshot|inspect|logs|eval
  args_json    TEXT NOT NULL,
  status       TEXT NOT NULL CHECK (status IN ('pending','delivered','done','failed','expired')),
  result_json  TEXT,
  created_at   TEXT NOT NULL,
  updated_at   TEXT NOT NULL
);
CREATE INDEX debug_commands_session ON debug_commands(session_id, status);
