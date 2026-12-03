CREATE TABLE members (
    id uuid PRIMARY KEY, email text NOT NULL UNIQUE, name text NOT NULL, password_hash text NOT NULL,
    role text NOT NULL CHECK (role IN ('admin','member')), enabled boolean NOT NULL DEFAULT true,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE web_sessions (
    token_hash text PRIMARY KEY, member_id uuid NOT NULL REFERENCES members, expires_at timestamptz NOT NULL
);
CREATE INDEX web_sessions_expiry ON web_sessions(expires_at);
CREATE TABLE relay_keys (
    id uuid PRIMARY KEY, member_id uuid NOT NULL REFERENCES members, name text NOT NULL,
    key_hash text NOT NULL UNIQUE, prefix text NOT NULL, enabled boolean NOT NULL DEFAULT true,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX relay_keys_owner ON relay_keys(member_id,created_at DESC);
CREATE TABLE pools (
    id uuid PRIMARY KEY, name text NOT NULL, base_url text NOT NULL,
    headers jsonb NOT NULL DEFAULT '{}', enabled boolean NOT NULL DEFAULT true, config_version bigint NOT NULL,
    deleted boolean NOT NULL DEFAULT false, created_at timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX pool_active_name ON pools(name) WHERE NOT deleted;
CREATE UNIQUE INDEX pool_active_url ON pools(base_url) WHERE NOT deleted;
CREATE TABLE accounts (
    id uuid PRIMARY KEY, pool_id uuid NOT NULL REFERENCES pools, owner_id uuid NOT NULL REFERENCES members,
    name text NOT NULL, secret_enc text NOT NULL, credential_fingerprint text NOT NULL, max_concurrency integer NOT NULL CHECK (max_concurrency BETWEEN 1 AND 10000),
    enabled boolean NOT NULL DEFAULT true, config_version bigint NOT NULL, deleted boolean NOT NULL DEFAULT false, created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX accounts_owner ON accounts(owner_id,created_at DESC);
CREATE UNIQUE INDEX account_active_credential ON accounts(pool_id,credential_fingerprint) WHERE NOT deleted;
CREATE INDEX accounts_pool ON accounts(pool_id,created_at DESC);
CREATE TABLE models (
    id uuid PRIMARY KEY, name text NOT NULL, enabled boolean NOT NULL DEFAULT true, config_version bigint NOT NULL,
    deleted boolean NOT NULL DEFAULT false, created_at timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX model_active_name ON models(name) WHERE NOT deleted;
CREATE TABLE mappings (
    id uuid PRIMARY KEY, model_id uuid NOT NULL REFERENCES models, pool_id uuid NOT NULL REFERENCES pools,
    protocol text NOT NULL CHECK (protocol IN ('chat','responses','messages')), upstream_model text NOT NULL,
    capabilities jsonb NOT NULL DEFAULT '[]', enabled boolean NOT NULL DEFAULT true, config_version bigint NOT NULL,
    deleted boolean NOT NULL DEFAULT false, created_at timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX mapping_target ON mappings(model_id,pool_id,protocol) WHERE NOT deleted;
CREATE TABLE config_state (singleton boolean PRIMARY KEY DEFAULT true CHECK(singleton), version bigint NOT NULL);
INSERT INTO config_state(singleton,version) VALUES (true,0);
CREATE TABLE config_outbox (
    version bigint PRIMARY KEY, event_id uuid NOT NULL UNIQUE, payload text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(), published_at timestamptz
);
CREATE INDEX config_outbox_pending ON config_outbox(version) WHERE published_at IS NULL;
CREATE TABLE instance_ack (
    instance_id text PRIMARY KEY, version bigint NOT NULL, status text NOT NULL, message text,
    received_at timestamptz NOT NULL, occurred_at timestamptz NOT NULL
);
CREATE TABLE consumed_events (event_id uuid PRIMARY KEY, received_at timestamptz NOT NULL DEFAULT now());
CREATE TABLE rejected_events (
    topic text NOT NULL, partition_id integer NOT NULL, record_offset bigint NOT NULL, reason text NOT NULL,
    received_at timestamptz NOT NULL DEFAULT now(), PRIMARY KEY(topic,partition_id,record_offset)
);
CREATE TABLE request_records (
    request_id uuid PRIMARY KEY, member_id uuid REFERENCES members, key_id uuid REFERENCES relay_keys,
    model_id uuid REFERENCES models, model_name text, pool_id uuid REFERENCES pools, account_id uuid REFERENCES accounts,
    owner_id uuid REFERENCES members, instance_id text NOT NULL, config_version bigint NOT NULL, operation text NOT NULL,
    protocol text NOT NULL, status text NOT NULL, http_status integer NOT NULL, upstream_status integer, upstream_request_id text, native jsonb NOT NULL,
    error_class text, input_tokens bigint CHECK(input_tokens>=0), output_tokens bigint CHECK(output_tokens>=0),
    cache_read_tokens bigint CHECK(cache_read_tokens>=0), cache_write_tokens bigint CHECK(cache_write_tokens>=0), usage_source text NOT NULL,
    started_at timestamptz NOT NULL, finished_at timestamptz NOT NULL, latency_ms bigint NOT NULL CHECK(latency_ms>=0)
);
CREATE INDEX requests_time ON request_records(started_at DESC,request_id);
CREATE INDEX requests_member ON request_records(member_id,started_at DESC);
CREATE INDEX requests_model ON request_records(model_id,started_at DESC);
CREATE INDEX requests_pool ON request_records(pool_id,started_at DESC);
CREATE INDEX requests_account ON request_records(account_id,started_at DESC);
CREATE INDEX requests_owner ON request_records(owner_id,started_at DESC);
CREATE INDEX requests_status ON request_records(status,started_at DESC);
CREATE TABLE resource_health (
    instance_id text NOT NULL, resource_type text NOT NULL, resource_id uuid NOT NULL,
    status text NOT NULL, health double precision, current_concurrency integer, cooldown_until timestamptz, updated_at timestamptz NOT NULL,
    PRIMARY KEY(instance_id,resource_type,resource_id)
);
CREATE INDEX resource_health_recent ON resource_health(resource_type,resource_id,updated_at DESC);
CREATE TABLE health_changes (
    event_id uuid PRIMARY KEY, instance_id text NOT NULL, resource_type text NOT NULL, resource_id uuid NOT NULL,
    status text NOT NULL, health double precision, current_concurrency integer, cooldown_until timestamptz, observed_at timestamptz NOT NULL
);
CREATE INDEX health_changes_time ON health_changes(observed_at DESC,event_id);
CREATE INDEX health_changes_resource ON health_changes(resource_type,resource_id,observed_at DESC);
