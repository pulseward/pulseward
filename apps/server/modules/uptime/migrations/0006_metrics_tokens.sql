-- Read-only tokens for the Prometheus metrics endpoint, one per project, stored as SHA-256.
CREATE TABLE uptime.metrics_tokens (
    project_id uuid PRIMARY KEY REFERENCES tenancy.projects (id) ON DELETE CASCADE,
    token_hash bytea NOT NULL UNIQUE,
    prefix text NOT NULL, -- shown to identify the token
    created_at timestamptz NOT NULL DEFAULT now()
);
