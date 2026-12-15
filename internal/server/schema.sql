-- Monitoring schema (MariaDB 10.6+ / MySQL 8+).
-- Statements are separated by a "next" marker comment line (see db.go).
-- Timestamps are unix seconds (BIGINT/INT UNSIGNED): no time zone ambiguity.

CREATE TABLE IF NOT EXISTS users (
  id         INT UNSIGNED AUTO_INCREMENT PRIMARY KEY,
  username   VARCHAR(64)  NOT NULL UNIQUE,
  pw_hash    VARCHAR(255) NOT NULL,
  created_at BIGINT       NOT NULL
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
-- next
CREATE TABLE IF NOT EXISTS sessions (
  token_hash BINARY(32)   NOT NULL PRIMARY KEY,
  user_id    INT UNSIGNED NOT NULL,
  created_at BIGINT       NOT NULL,
  expires_at BIGINT       NOT NULL,
  INDEX idx_sessions_expires (expires_at),
  CONSTRAINT fk_sessions_user FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE
) ENGINE=InnoDB;
-- next
CREATE TABLE IF NOT EXISTS enroll_tokens (
  token_hash BINARY(32) NOT NULL PRIMARY KEY,
  created_at BIGINT     NOT NULL,
  expires_at BIGINT     NOT NULL,
  used_at    BIGINT     NULL,
  host_id    CHAR(36)   NULL
) ENGINE=InnoDB;
-- next
CREATE TABLE IF NOT EXISTS hosts (
  id          CHAR(36)     NOT NULL PRIMARY KEY,
  name        VARCHAR(128) NOT NULL,
  secret_hash BINARY(32)   NOT NULL,
  static_json MEDIUMTEXT   NULL,
  disks_json  MEDIUMTEXT   NULL,
  created_at  BIGINT       NOT NULL,
  last_seen   BIGINT       NULL
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
-- next
CREATE TABLE IF NOT EXISTS host_10s (
  host_id CHAR(36) NOT NULL, ts INT UNSIGNED NOT NULL,
  cpu FLOAT NULL, cpu_max FLOAT NULL, mem FLOAT NULL, mem_max FLOAT NULL, swap FLOAT NULL,
  load1 FLOAT NULL, temp FLOAT NULL, temp_max FLOAT NULL, power FLOAT NULL,
  disk_r DOUBLE NULL, disk_w DOUBLE NULL, net_rx DOUBLE NULL, net_tx DOUBLE NULL,
  PRIMARY KEY (host_id, ts)
) ENGINE=InnoDB;
-- next
CREATE TABLE IF NOT EXISTS host_1m LIKE host_10s;
-- next
CREATE TABLE IF NOT EXISTS host_1h LIKE host_10s;
-- next
CREATE TABLE IF NOT EXISTS container_10s (
  host_id CHAR(36) NOT NULL, name VARCHAR(128) NOT NULL, ts INT UNSIGNED NOT NULL,
  cpu FLOAT NULL, cpu_max FLOAT NULL, mem DOUBLE NULL, mem_max DOUBLE NULL,
  net_rx DOUBLE NULL, net_tx DOUBLE NULL, blk_r DOUBLE NULL, blk_w DOUBLE NULL,
  PRIMARY KEY (host_id, name, ts)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
-- next
CREATE TABLE IF NOT EXISTS container_1m LIKE container_10s;
-- next
CREATE TABLE IF NOT EXISTS container_1h LIKE container_10s;
-- next
CREATE TABLE IF NOT EXISTS disk_1h (
  host_id CHAR(36) NOT NULL, mount VARCHAR(255) NOT NULL, ts INT UNSIGNED NOT NULL,
  used BIGINT UNSIGNED NOT NULL, total BIGINT UNSIGNED NOT NULL,
  PRIMARY KEY (host_id, mount, ts)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
-- next
CREATE TABLE IF NOT EXISTS dashboards (
  id         CHAR(36)     NOT NULL PRIMARY KEY,
  owner_id   INT UNSIGNED NULL,
  name       VARCHAR(128) NOT NULL,
  widgets    MEDIUMTEXT   NOT NULL,
  position   INT          NOT NULL DEFAULT 0,
  updated_at BIGINT       NOT NULL
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
-- next
CREATE TABLE IF NOT EXISTS settings (
  k VARCHAR(64) NOT NULL PRIMARY KEY,
  v MEDIUMTEXT  NOT NULL
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
-- next
CREATE TABLE IF NOT EXISTS alerts (
  id         BIGINT UNSIGNED AUTO_INCREMENT PRIMARY KEY,
  host_id    CHAR(36)     NOT NULL,
  kind       VARCHAR(16)  NOT NULL,
  target     VARCHAR(255) NOT NULL DEFAULT '',
  started_at BIGINT       NOT NULL,
  ended_at   BIGINT       NULL,
  value      DOUBLE       NULL,
  message    VARCHAR(512) NOT NULL,
  INDEX idx_alerts_started (started_at),
  INDEX idx_alerts_open (ended_at),
  INDEX idx_alerts_host (host_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
-- next
CREATE TABLE IF NOT EXISTS nas (
  host_id    CHAR(36)      NOT NULL PRIMARY KEY,
  kind       VARCHAR(16)   NOT NULL,
  url        VARCHAR(512)  NOT NULL,
  username   VARCHAR(128)  NOT NULL,
  secret_enc VARBINARY(512) NOT NULL,
  cert_pin   VARCHAR(64)   NOT NULL DEFAULT '',
  created_at BIGINT        NOT NULL
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4;
