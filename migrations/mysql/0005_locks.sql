-- A prefix digest is present while a lease is active. Only exclusive leases
-- occupy the auxiliary table. Ancestor checks run under the workspace fence.
CREATE TABLE IF NOT EXISTS workspace_locks (
  lock_id       CHAR(26) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NOT NULL,
  workspace_id  CHAR(26) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NOT NULL,
  path_prefix   VARBINARY(4096) NOT NULL,
  mode          VARCHAR(16) NOT NULL,
  owner_ref         VARBINARY(255) NOT NULL,
  owner_type VARCHAR(16) NULL,
  owner_principal_uid CHAR(26) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NULL,
  holder_instance_id VARBINARY(64) NULL,
  fencing_token BIGINT UNSIGNED NOT NULL,
  active_key    CHAR(64) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NULL,
  ttl_seconds   INT UNSIGNED NOT NULL DEFAULT 1800,
  status        VARCHAR(16) NOT NULL DEFAULT 'active',
  acquired_at_us BIGINT NOT NULL,
  heartbeat_at_us BIGINT NOT NULL,
  expires_at_us BIGINT NOT NULL,
  released_at_us BIGINT NULL,
  reason        VARCHAR(1024) NULL,
  PRIMARY KEY (lock_id),
  KEY idx_locks_active (workspace_id, status, expires_at_us),
  KEY idx_locks_expiry (status, expires_at_us),
  KEY idx_locks_owner (owner_ref, status)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS lock_exclusive_active (
  workspace_id CHAR(26) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NOT NULL,
  active_key   CHAR(64) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NOT NULL,
  lock_id      CHAR(26) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NOT NULL,
  PRIMARY KEY (workspace_id, active_key),
  UNIQUE KEY uk_lock_exclusive_lock (lock_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;
