CREATE TABLE app_logs (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  app_id TEXT NOT NULL REFERENCES apps(id) ON DELETE CASCADE,
  device_id TEXT REFERENCES devices(id) ON DELETE CASCADE,
  source TEXT NOT NULL CHECK (source IN ('device','preview','backend','server')),
  level TEXT NOT NULL,
  message TEXT NOT NULL CHECK (length(CAST(message AS BLOB)) <= 2048),
  created_at TEXT NOT NULL
);
CREATE INDEX app_logs_app_id_id ON app_logs(app_id, id);
