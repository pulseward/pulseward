-- Comments on issues. Moved with the issue on merge; deleted with it.
CREATE TABLE errors.issue_comments (
    id uuid PRIMARY KEY DEFAULT uuidv7(),
    issue_id uuid NOT NULL REFERENCES errors.issues (id) ON DELETE CASCADE,
    project_id uuid NOT NULL REFERENCES tenancy.projects (id) ON DELETE CASCADE,
    user_id uuid REFERENCES auth.users (id) ON DELETE SET NULL,
    body text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX issue_comments_issue_idx ON errors.issue_comments (issue_id, created_at);
