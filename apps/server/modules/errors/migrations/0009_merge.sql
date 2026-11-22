-- Merged issues: the fingerprints of issues merged into another one keep routing new events to it.
CREATE TABLE errors.issue_aliases (
    project_id uuid NOT NULL REFERENCES tenancy.projects (id) ON DELETE CASCADE,
    fingerprint bytea NOT NULL,
    issue_id uuid NOT NULL REFERENCES errors.issues (id) ON DELETE CASCADE,
    PRIMARY KEY (project_id, fingerprint)
);
CREATE INDEX issue_aliases_issue_idx ON errors.issue_aliases (issue_id);
