CREATE TABLE invitations (
    id uuid PRIMARY KEY,
    code_hash text NOT NULL UNIQUE CHECK (code_hash ~ '^[0-9a-f]{64}$'),
    created_by uuid NOT NULL REFERENCES members(id),
    created_at timestamptz NOT NULL DEFAULT now(),
    used_by uuid UNIQUE REFERENCES members(id),
    used_at timestamptz,
    CHECK ((used_by IS NULL) = (used_at IS NULL))
);
