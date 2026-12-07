-- The last policy fetch per project (selftest.go): when an app last pulled its policy, and when it
-- last reported guarded requests (X-Pulseward-Guarded), written at most once a minute per project.
CREATE TABLE security.policy_fetches (
    project_id uuid PRIMARY KEY REFERENCES tenancy.projects ON DELETE CASCADE,
    fetched_at timestamptz NOT NULL,
    guarded_at timestamptz
);
