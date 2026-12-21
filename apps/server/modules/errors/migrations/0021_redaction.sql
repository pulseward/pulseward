-- Per-project privacy rules at ingest (privacy.go), like observe.redaction: field names whose value
-- is replaced (exact or * globs, case-insensitive) and built-in masks for text.
CREATE TABLE errors.redaction (
    project_id uuid PRIMARY KEY REFERENCES tenancy.projects (id) ON DELETE CASCADE,
    drop_keys text[] NOT NULL DEFAULT '{}', -- at most 50
    mask text[] NOT NULL DEFAULT '{}', -- of email, card, iban, token, ip
    updated_at timestamptz NOT NULL DEFAULT now()
);
