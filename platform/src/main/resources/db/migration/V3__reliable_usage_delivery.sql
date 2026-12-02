ALTER TABLE usage_outbox
    ADD COLUMN claim_token uuid,
    ADD COLUMN lease_until timestamptz,
    ADD CHECK ((claim_token IS NULL) = (lease_until IS NULL));

-- Existing JSONB snapshots have no byte-for-byte journal representation to backfill.
ALTER TABLE usage_events ADD COLUMN gateway_raw bytea;

-- A legacy publisher confirmation proves neither independent consumer committed.
-- Replaying the original event preserves finalized settlements and statistics by request ID.
UPDATE usage_outbox o SET published_at=NULL, available_at=now(), last_error=NULL
WHERE o.published_at IS NOT NULL AND (
    NOT EXISTS (SELECT FROM usage_settlements s WHERE s.request_id=o.request_id)
    OR NOT EXISTS (SELECT FROM usage_statistics s WHERE s.request_id=o.request_id));

CREATE TABLE usage_delivery_errors (
    queue_name text NOT NULL,
    failure_key text NOT NULL,
    request_id text,
    reason text NOT NULL,
    attempts integer NOT NULL DEFAULT 1,
    created_at timestamptz NOT NULL DEFAULT now(),
    last_seen_at timestamptz NOT NULL DEFAULT now(),
    recovered_at timestamptz,
    PRIMARY KEY (queue_name, failure_key)
);
CREATE INDEX usage_delivery_errors_active ON usage_delivery_errors(last_seen_at DESC)
    WHERE recovered_at IS NULL;
INSERT INTO usage_delivery_errors(queue_name,failure_key,request_id,reason,attempts,created_at,last_seen_at,recovered_at)
SELECT CASE group_id WHEN 'relay-billing' THEN 'relay.usage.billing'
                     WHEN 'relay-analytics' THEN 'relay.usage.analytics' ELSE group_id END,
    'legacy/' || topic || '/' || partition_id || '/' || message_offset,
    request_id,reason,attempts,created_at,last_seen_at,recovered_at FROM usage_consumer_errors;
DROP TABLE usage_consumer_errors;

CREATE TABLE usage_listener_progress (
    queue_name text PRIMARY KEY,
    last_success_at timestamptz NOT NULL
);

-- Bytea accepts even malformed JSON from a durable gateway cursor.
CREATE TABLE usage_quarantine (
    source_cursor bigint PRIMARY KEY,
    request_id text,
    payload bytea NOT NULL,
    reason text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);
