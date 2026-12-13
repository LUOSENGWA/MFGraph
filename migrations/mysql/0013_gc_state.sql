CREATE TABLE IF NOT EXISTS gc_state (
  workspace_id CHAR(26) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NOT NULL,
  epoch BIGINT UNSIGNED NOT NULL DEFAULT 0,
  last_mark_at_us BIGINT NULL,
  last_sweep_at_us BIGINT NULL,
  grace_seconds INT UNSIGNED NOT NULL DEFAULT 86400,
  last_error VARCHAR(1024) NULL,
  PRIMARY KEY (workspace_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;
