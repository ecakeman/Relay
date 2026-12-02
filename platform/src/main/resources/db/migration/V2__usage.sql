CREATE TABLE collector_checkpoints (
    source text PRIMARY KEY,
    cursor_value bigint NOT NULL DEFAULT 0 CHECK (cursor_value >= 0),
    last_collection_at timestamptz,
    last_error text
);
INSERT INTO collector_checkpoints(source) VALUES ('gateway');

-- Keep the original gateway evidence even when a source record cannot be billed.
CREATE TABLE usage_events (
    request_id uuid PRIMARY KEY,
    source_cursor bigint NOT NULL UNIQUE,
    user_id bigint NOT NULL,
    key_id bigint NOT NULL,
    project_id text NOT NULL,
    model text NOT NULL,
    provider text NOT NULL,
    started_at timestamptz NOT NULL,
    ended_at timestamptz NOT NULL,
    status text NOT NULL,
    http_status integer NOT NULL,
    input_tokens bigint,
    output_tokens bigint,
    total_tokens bigint,
    usage_status text NOT NULL CHECK (usage_status IN ('REPORTED','MISSING','ESTIMATED','PARTIAL')),
    duration_ms bigint NOT NULL,
    payload jsonb NOT NULL,
    received_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX usage_events_user_time ON usage_events(user_id,started_at DESC,request_id);
CREATE INDEX usage_events_key_time ON usage_events(key_id,started_at DESC);
CREATE INDEX usage_events_time ON usage_events(started_at DESC,request_id);

CREATE TABLE usage_outbox (
    request_id uuid PRIMARY KEY REFERENCES usage_events,
    available_at timestamptz NOT NULL DEFAULT now(),
    published_at timestamptz,
    attempts integer NOT NULL DEFAULT 0,
    last_error text
);
CREATE INDEX usage_outbox_due ON usage_outbox(available_at) WHERE published_at IS NULL;

CREATE TABLE usage_settlements (
    request_id uuid PRIMARY KEY REFERENCES usage_events,
    status text NOT NULL CHECK (status IN ('SETTLED','NO_CHARGE','NEEDS_REVIEW')),
    reason text NOT NULL,
    price_id bigint REFERENCES model_prices,
    input_price numeric(24,6),
    output_price numeric(24,6),
    amount numeric(24,6) CHECK (amount >= 0),
    settled_at timestamptz NOT NULL DEFAULT now(),
    CHECK ((status = 'NEEDS_REVIEW' AND amount IS NULL) OR (status <> 'NEEDS_REVIEW' AND amount IS NOT NULL))
);
CREATE INDEX usage_settlements_review ON usage_settlements(settled_at) WHERE status = 'NEEDS_REVIEW';

-- One analytics fact per logical call. Reports aggregate inside PostgreSQL, independent of billing.
CREATE TABLE usage_statistics (
    request_id uuid PRIMARY KEY REFERENCES usage_events,
    user_id bigint NOT NULL,
    key_id bigint NOT NULL,
    project_id text NOT NULL,
    model text NOT NULL,
    started_at timestamptz NOT NULL,
    status text NOT NULL,
    success boolean NOT NULL,
    duration_ms bigint NOT NULL,
    input_tokens bigint,
    output_tokens bigint,
    total_tokens bigint,
    usage_status text NOT NULL
);
CREATE INDEX usage_statistics_user_time ON usage_statistics(user_id,started_at);
CREATE INDEX usage_statistics_key_time ON usage_statistics(key_id,started_at);

CREATE TABLE usage_consumer_errors (
    group_id text NOT NULL,
    topic text NOT NULL,
    partition_id integer NOT NULL,
    message_offset bigint NOT NULL,
    request_id text,
    reason text NOT NULL,
    attempts integer NOT NULL DEFAULT 1,
    created_at timestamptz NOT NULL DEFAULT now(),
    last_seen_at timestamptz NOT NULL DEFAULT now(),
    recovered_at timestamptz,
    PRIMARY KEY(group_id,topic,partition_id,message_offset)
);
CREATE INDEX usage_consumer_errors_active ON usage_consumer_errors(last_seen_at DESC) WHERE recovered_at IS NULL;
