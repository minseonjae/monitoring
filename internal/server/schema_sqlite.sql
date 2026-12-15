-- SQLite variant of schema.sql (same tables and columns).
-- Statements are separated by a "next" marker comment line (see db.go).

CREATE TABLE IF NOT EXISTS users (
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  username   TEXT    NOT NULL UNIQUE,
  pw_hash    TEXT    NOT NULL,
  created_at INTEGER NOT NULL
);
-- next
CREATE TABLE IF NOT EXISTS sessions (
  token_hash BLOB    NOT NULL PRIMARY KEY,
  user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  created_at INTEGER NOT NULL,
  expires_at INTEGER NOT NULL
);
-- next
CREATE INDEX IF NOT EXISTS idx_sessions_expires ON sessions(expires_at);
-- next
CREATE TABLE IF NOT EXISTS enroll_tokens (
  token_hash BLOB    NOT NULL PRIMARY KEY,
  created_at INTEGER NOT NULL,
  expires_at INTEGER NOT NULL,
  used_at    INTEGER NULL,
  host_id    TEXT    NULL
);
-- next
CREATE TABLE IF NOT EXISTS hosts (
  id          TEXT    NOT NULL PRIMARY KEY,
  name        TEXT    NOT NULL,
  secret_hash BLOB    NOT NULL,
  static_json TEXT    NULL,
  disks_json  TEXT    NULL,
  created_at  INTEGER NOT NULL,
  last_seen   INTEGER NULL
);
-- next
CREATE TABLE IF NOT EXISTS host_10s (
  host_id TEXT NOT NULL, ts INTEGER NOT NULL,
  cpu REAL, cpu_max REAL, mem REAL, mem_max REAL, swap REAL,
  load1 REAL, temp REAL, temp_max REAL, power REAL,
  disk_r REAL, disk_w REAL, net_rx REAL, net_tx REAL,
  PRIMARY KEY (host_id, ts)
);
-- next
CREATE TABLE IF NOT EXISTS host_1m (
  host_id TEXT NOT NULL, ts INTEGER NOT NULL,
  cpu REAL, cpu_max REAL, mem REAL, mem_max REAL, swap REAL,
  load1 REAL, temp REAL, temp_max REAL, power REAL,
  disk_r REAL, disk_w REAL, net_rx REAL, net_tx REAL,
  PRIMARY KEY (host_id, ts)
);
-- next
CREATE TABLE IF NOT EXISTS host_1h (
  host_id TEXT NOT NULL, ts INTEGER NOT NULL,
  cpu REAL, cpu_max REAL, mem REAL, mem_max REAL, swap REAL,
  load1 REAL, temp REAL, temp_max REAL, power REAL,
  disk_r REAL, disk_w REAL, net_rx REAL, net_tx REAL,
  PRIMARY KEY (host_id, ts)
);
-- next
CREATE TABLE IF NOT EXISTS container_10s (
  host_id TEXT NOT NULL, name TEXT NOT NULL, ts INTEGER NOT NULL,
  cpu REAL, cpu_max REAL, mem REAL, mem_max REAL,
  net_rx REAL, net_tx REAL, blk_r REAL, blk_w REAL,
  PRIMARY KEY (host_id, name, ts)
);
-- next
CREATE TABLE IF NOT EXISTS container_1m (
  host_id TEXT NOT NULL, name TEXT NOT NULL, ts INTEGER NOT NULL,
  cpu REAL, cpu_max REAL, mem REAL, mem_max REAL,
  net_rx REAL, net_tx REAL, blk_r REAL, blk_w REAL,
  PRIMARY KEY (host_id, name, ts)
);
-- next
CREATE TABLE IF NOT EXISTS container_1h (
  host_id TEXT NOT NULL, name TEXT NOT NULL, ts INTEGER NOT NULL,
  cpu REAL, cpu_max REAL, mem REAL, mem_max REAL,
  net_rx REAL, net_tx REAL, blk_r REAL, blk_w REAL,
  PRIMARY KEY (host_id, name, ts)
);
-- next
CREATE TABLE IF NOT EXISTS disk_1h (
  host_id TEXT NOT NULL, mount TEXT NOT NULL, ts INTEGER NOT NULL,
  used INTEGER NOT NULL, total INTEGER NOT NULL,
  PRIMARY KEY (host_id, mount, ts)
);
-- next
CREATE TABLE IF NOT EXISTS dashboards (
  id         TEXT    NOT NULL PRIMARY KEY,
  owner_id   INTEGER NULL,
  name       TEXT    NOT NULL,
  widgets    TEXT    NOT NULL,
  position   INTEGER NOT NULL DEFAULT 0,
  updated_at INTEGER NOT NULL
);
-- next
CREATE TABLE IF NOT EXISTS settings (
  k TEXT NOT NULL PRIMARY KEY,
  v TEXT NOT NULL
);
-- next
CREATE TABLE IF NOT EXISTS alerts (
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  host_id    TEXT    NOT NULL,
  kind       TEXT    NOT NULL,
  target     TEXT    NOT NULL DEFAULT '',
  started_at INTEGER NOT NULL,
  ended_at   INTEGER NULL,
  value      REAL    NULL,
  message    TEXT    NOT NULL
);
-- next
CREATE INDEX IF NOT EXISTS idx_alerts_started ON alerts(started_at);
-- next
CREATE INDEX IF NOT EXISTS idx_alerts_open ON alerts(ended_at);
-- next
CREATE INDEX IF NOT EXISTS idx_alerts_host ON alerts(host_id);
-- next
CREATE TABLE IF NOT EXISTS nas (
  host_id    TEXT    NOT NULL PRIMARY KEY,
  kind       TEXT    NOT NULL,
  url        TEXT    NOT NULL,
  username   TEXT    NOT NULL,
  secret_enc BLOB    NOT NULL,
  cert_pin   TEXT    NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL
);
