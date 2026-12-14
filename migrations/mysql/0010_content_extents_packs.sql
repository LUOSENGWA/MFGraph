-- Existing blobs retain their whole-file key and content hash.
ALTER TABLE blobs ADD COLUMN chunking VARCHAR(16) NULL;

CREATE TABLE IF NOT EXISTS packs (
  workspace_id CHAR(26) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NOT NULL,
  pack_id CHAR(26) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NOT NULL,
  storage_key VARBINARY(1024) NOT NULL,
  size_bytes BIGINT UNSIGNED NOT NULL,
  sha256 CHAR(64) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NOT NULL,
  status VARCHAR(32) NOT NULL DEFAULT 'live',
  created_at_us BIGINT NOT NULL,
  PRIMARY KEY (workspace_id, pack_id),
  UNIQUE KEY uk_packs_sha (workspace_id, sha256),
  KEY idx_packs_gc (workspace_id, status, created_at_us)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

CREATE TABLE IF NOT EXISTS chunks (
  workspace_id CHAR(26) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NOT NULL,
  chunk_hash CHAR(64) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NOT NULL,
  pack_id CHAR(26) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NOT NULL,
  offset_bytes BIGINT UNSIGNED NOT NULL,
  length_bytes BIGINT UNSIGNED NOT NULL,
  created_at_us BIGINT NOT NULL,
  PRIMARY KEY (workspace_id, chunk_hash, pack_id, offset_bytes),
  KEY idx_chunks_gc (workspace_id, created_at_us),
  KEY idx_chunks_pack (workspace_id, pack_id, offset_bytes)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

-- A legacy whole object has a nonempty blobs.storage_key and no rows here.
-- New objects have one or more extents, with offsets relative to the object.
CREATE TABLE IF NOT EXISTS blob_extents (
  workspace_id CHAR(26) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NOT NULL,
  blob_hash CHAR(64) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NOT NULL,
  extent_index INT UNSIGNED NOT NULL,
  storage_key VARBINARY(1024) NOT NULL,
  offset_bytes BIGINT UNSIGNED NOT NULL,
  length_bytes BIGINT UNSIGNED NOT NULL,
  chunk_hash CHAR(64) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NULL,
  object_version VARBINARY(1024) NULL,
  created_at_us BIGINT NOT NULL,
  PRIMARY KEY (workspace_id, blob_hash, extent_index),
  KEY idx_extents_object (workspace_id, storage_key),
  KEY idx_extents_chunk (workspace_id, chunk_hash)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

-- A frozen manifest can be retried after native multipart assembly or a crash.
ALTER TABLE upload_sessions ADD COLUMN manifest_hash CHAR(64) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NULL;
ALTER TABLE upload_sessions ADD COLUMN result_hash CHAR(64) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NULL;
ALTER TABLE upload_sessions ADD COLUMN created_by_type VARCHAR(16) NULL;
ALTER TABLE upload_sessions ADD COLUMN cleaned_at_us BIGINT NULL;
ALTER TABLE upload_sessions ADD COLUMN chunking VARCHAR(16) NULL;
ALTER TABLE upload_sessions ADD COLUMN verified_bytes BIGINT UNSIGNED NULL;
ALTER TABLE upload_sessions ADD COLUMN hash_state VARBINARY(256) NULL;
ALTER TABLE upload_parts ADD COLUMN object_version VARBINARY(1024) NULL;

-- Older writers leave these markers NULL. The application can meter old
-- content in bounded batches while new uploads are being completed.
ALTER TABLE blobs ADD COLUMN usage_counted_at_us BIGINT NULL;
ALTER TABLE blobs ADD KEY idx_blobs_usage (usage_counted_at_us, workspace_id, blob_hash);
ALTER TABLE workspace_usage ADD COLUMN usage_started_at_us BIGINT NULL;
