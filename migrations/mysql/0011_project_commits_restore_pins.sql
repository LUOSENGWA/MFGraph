CREATE TABLE IF NOT EXISTS project_commits (
  project_commit_id   CHAR(26) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NOT NULL,
  project_id          CHAR(26) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NOT NULL,
  parent_commit_id    CHAR(26) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NULL,
  author_ref        VARBINARY(255) NOT NULL,
  author_type VARCHAR(16) NULL,
  author_principal_uid CHAR(26) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NULL,
  message             VARCHAR(1024) NOT NULL,
  observed_event_seq  BIGINT UNSIGNED NOT NULL DEFAULT 0,
  consistency         VARCHAR(16) NOT NULL DEFAULT 'observed',
  created_at_us       BIGINT NOT NULL,
  PRIMARY KEY (project_commit_id),
  KEY idx_project_commits_timeline (project_id, created_at_us, project_commit_id),
  KEY idx_project_commits_parent (parent_commit_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS project_commit_entries (
  project_commit_id CHAR(26) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NOT NULL,
  workspace_id      CHAR(26) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NOT NULL,
  snapshot_id       CHAR(26) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NOT NULL,
  branch_id         CHAR(26) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NULL,
  ref_name          VARBINARY(512) NOT NULL,
  project_node_id   CHAR(26) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NULL,
  observed_at_us    BIGINT NOT NULL,
  PRIMARY KEY (project_commit_id, workspace_id),
  KEY idx_pce_snapshot (snapshot_id),
  KEY idx_pce_workspace (workspace_id, project_commit_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS project_refs (
  project_id        CHAR(26) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NOT NULL,
  ref_name          VARBINARY(512) NOT NULL,
  project_commit_id CHAR(26) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NOT NULL,
  generation        BIGINT UNSIGNED NOT NULL DEFAULT 1,
  updated_at_us     BIGINT NOT NULL,
  PRIMARY KEY (project_id, ref_name),
  KEY idx_project_refs_commit (project_commit_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS snapshot_pins (
  pin_id            CHAR(26) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NOT NULL,
  snapshot_id       CHAR(26) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NOT NULL,
  workspace_id      CHAR(26) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NOT NULL,
  owner_ref         VARBINARY(255) NOT NULL,
  owner_type VARCHAR(16) NULL,
  owner_principal_uid CHAR(26) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NULL,
  reason            VARCHAR(255) NOT NULL,
  status            VARCHAR(16) NOT NULL DEFAULT 'active',
  expires_at_us     BIGINT NULL,
  created_at_us     BIGINT NOT NULL,
  released_at_us    BIGINT NULL,
  PRIMARY KEY (pin_id),
  KEY idx_pins_snapshot (snapshot_id, status, expires_at_us),
  KEY idx_pins_workspace (workspace_id, status)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS project_restore_operations (
  operation_id      CHAR(26) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NOT NULL,
  project_id        CHAR(26) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NOT NULL,
  project_commit_id CHAR(26) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NOT NULL,
  status            VARCHAR(24) NOT NULL DEFAULT 'pending',
  attempt INT UNSIGNED NOT NULL DEFAULT 1,
  requested_by_ref  VARBINARY(255) NOT NULL,
  requested_by_type VARCHAR(16) NULL,
  requested_by_principal_uid CHAR(26) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NULL,
  created_at_us     BIGINT NOT NULL,
  updated_at_us     BIGINT NOT NULL,
  PRIMARY KEY (operation_id),
  KEY idx_proj_restore_project (project_id, created_at_us),
  KEY idx_proj_restore_status (status, updated_at_us)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS project_restore_entries (
  operation_id          CHAR(26) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NOT NULL,
  workspace_id          CHAR(26) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NOT NULL,
  branch_id CHAR(26) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NOT NULL,
  expected_generation BIGINT UNSIGNED NOT NULL,
  restored_snapshot_id CHAR(26) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NULL,
  target_snapshot_id    CHAR(26) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NOT NULL,
  pre_restore_snapshot_id CHAR(26) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NULL,
  status                VARCHAR(24) NOT NULL DEFAULT 'pending',
  error_code            VARCHAR(64) NULL,
  error_message         VARCHAR(1024) NULL,
  updated_at_us         BIGINT NOT NULL,
  PRIMARY KEY (operation_id, workspace_id),
  KEY idx_proj_restore_ws (workspace_id, operation_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;
