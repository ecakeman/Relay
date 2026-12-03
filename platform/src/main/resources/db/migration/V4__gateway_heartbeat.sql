CREATE TABLE gateway_instances (
    instance_id text PRIMARY KEY,
    boot_id uuid,
    boot_started_at timestamptz,
    last_seen_at timestamptz,
    config_version bigint CHECK (config_version >= 0),
    CHECK (num_nonnulls(boot_id,boot_started_at,last_seen_at,config_version) IN (0,4))
);

-- Legacy ACKs lack boot identity and supply no evidence of presence after an upgrade.
INSERT INTO gateway_instances(instance_id) SELECT instance_id FROM instance_ack;
DELETE FROM instance_ack;
ALTER TABLE instance_ack DROP CONSTRAINT instance_ack_pkey,
    ADD COLUMN boot_id uuid NOT NULL,
    ADD COLUMN boot_started_at timestamptz NOT NULL,
    ADD PRIMARY KEY(instance_id,boot_id);
