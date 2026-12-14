CREATE TABLE IF NOT EXISTS derived_artifacts (
  artifact_id CHAR(26) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NOT NULL,
  workspace_id CHAR(26) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NOT NULL,
  source_hash CHAR(64) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NOT NULL,
  kind        VARCHAR(32) NOT NULL,
  storage_key VARBINARY(1024) NOT NULL,
  mime        VARCHAR(255) NULL,
  size_bytes  BIGINT UNSIGNED NOT NULL DEFAULT 0,
  metadata_json LONGTEXT NULL,
  status      VARCHAR(16) NOT NULL DEFAULT 'ready',
  created_at_us BIGINT NOT NULL,
  expires_at_us BIGINT NULL,
  PRIMARY KEY (artifact_id),
  UNIQUE KEY uk_artifact_source (workspace_id, source_hash, kind),
  KEY idx_artifacts_gc (status, expires_at_us)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;
