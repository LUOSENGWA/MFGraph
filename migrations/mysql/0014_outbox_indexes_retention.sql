-- Reserve delivery IDs under one transaction lock before commit. Older
-- writers leave id NULL, so their backlog drains first in the original order.
CREATE TABLE IF NOT EXISTS outbox_sequence (
  singleton TINYINT NOT NULL,
  last_allocated BIGINT NOT NULL,
  PRIMARY KEY (singleton)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin;

ALTER TABLE outbox_events ADD COLUMN id BIGINT NULL;
ALTER TABLE outbox_events ADD UNIQUE KEY uk_outbox_order (id);
ALTER TABLE outbox_events ADD KEY idx_outbox_delivery (status, id, created_at_us, event_id);
ALTER TABLE outbox_events ADD COLUMN last_error VARCHAR(1024) NULL;
ALTER TABLE outbox_events ADD COLUMN dead_at_us BIGINT NULL;
-- Backlog diagnostics and bounded deletion use different orderings from
-- commit-order delivery. Retention is based on publication time.
ALTER TABLE outbox_events ADD KEY idx_outbox_status_created (status, created_at_us, event_id);
ALTER TABLE outbox_events ADD KEY idx_outbox_published (status, published_at_us, event_id);
