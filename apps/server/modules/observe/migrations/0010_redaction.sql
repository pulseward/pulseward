-- Per-project redaction at ingest (redact.go): attribute keys to drop (exact or * globs) and the
-- built-in masks applied to log bodies and string attributes before rows are stored.
CREATE TABLE observe.redaction (
    project_id uuid PRIMARY KEY REFERENCES tenancy.projects (id) ON DELETE CASCADE,
    drop_keys text[] NOT NULL DEFAULT '{}', -- at most 50
    mask text[] NOT NULL DEFAULT '{}', -- of email, card, iban, token, ip
    updated_at timestamptz NOT NULL DEFAULT now()
);
