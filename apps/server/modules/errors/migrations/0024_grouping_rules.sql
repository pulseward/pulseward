-- Grouping rules per project (grouping.go), first match wins:
-- [{"attribute": "message|type|transaction", "pattern": "<glob>", "fingerprint": ["...", "{{ default }}", ...]}].
CREATE TABLE errors.grouping_rules (
    project_id uuid PRIMARY KEY REFERENCES tenancy.projects (id) ON DELETE CASCADE,
    rules jsonb NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now()
);
