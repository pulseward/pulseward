-- Comments on findings (Markdown), deleted with the finding.
CREATE TABLE security.finding_comments (
    id uuid PRIMARY KEY DEFAULT uuidv7(),
    finding_id uuid NOT NULL REFERENCES security.findings (id) ON DELETE CASCADE,
    project_id uuid NOT NULL REFERENCES tenancy.projects (id) ON DELETE CASCADE,
    user_id uuid REFERENCES auth.users (id) ON DELETE SET NULL,
    body text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX finding_comments_finding_idx ON security.finding_comments (finding_id, created_at);
