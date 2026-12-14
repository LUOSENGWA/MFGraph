-- Serialize overlapping lease changes and final write checks on this row.
CREATE TABLE IF NOT EXISTS workspace_fencing (
  workspace_id CHAR(26) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NOT NULL,
  fencing_token BIGINT UNSIGNED NOT NULL DEFAULT 0,
  updated_at_us BIGINT NOT NULL,
  PRIMARY KEY (workspace_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;
