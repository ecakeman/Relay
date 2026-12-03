ALTER TABLE config_outbox ADD COLUMN legacy_prefix_pending boolean NOT NULL DEFAULT false;
UPDATE config_outbox SET legacy_prefix_pending = true
WHERE payload::jsonb #>> '{change,operation}' = 'protect_pool_headers';
CREATE INDEX config_outbox_legacy_prefix ON config_outbox(version) WHERE legacy_prefix_pending;
