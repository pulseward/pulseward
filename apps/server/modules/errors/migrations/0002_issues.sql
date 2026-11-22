-- Issues group events by fingerprint. `number` is the per-project human-readable ID ("WEB-42"):
-- assigned once from issue_counters, never reused or renumbered.
CREATE TABLE errors.issue_counters (
    project_id uuid PRIMARY KEY REFERENCES tenancy.projects (id) ON DELETE CASCADE,
    last_number bigint NOT NULL
);

CREATE TABLE errors.issues (
    id uuid PRIMARY KEY DEFAULT uuidv7(),
    project_id uuid NOT NULL REFERENCES tenancy.projects (id) ON DELETE CASCADE,
    number bigint NOT NULL,
    fingerprint bytea NOT NULL, -- SHA-256 of the grouping components
    title text NOT NULL,
    culprit text NOT NULL DEFAULT '',
    type text NOT NULL DEFAULT '', -- exception type, '' for message events
    level text NOT NULL,
    platform text NOT NULL DEFAULT '',
    status text NOT NULL DEFAULT 'unresolved' CHECK (status IN ('unresolved', 'resolved', 'ignored')),
    status_changed_at timestamptz,
    status_changed_by uuid REFERENCES auth.users (id) ON DELETE SET NULL,
    first_seen timestamptz NOT NULL,
    last_seen timestamptz NOT NULL,
    event_count bigint NOT NULL DEFAULT 0,
    first_release text NOT NULL DEFAULT '',
    last_release text NOT NULL DEFAULT '',
    UNIQUE (project_id, fingerprint),
    UNIQUE (project_id, number)
);
CREATE INDEX issues_last_seen_idx ON errors.issues (project_id, status, last_seen DESC);

-- Per environment, so the environment filter can list and count issues without scanning events.
CREATE TABLE errors.issue_environments (
    issue_id uuid NOT NULL REFERENCES errors.issues (id) ON DELETE CASCADE,
    environment text NOT NULL,
    first_seen timestamptz NOT NULL,
    last_seen timestamptz NOT NULL,
    event_count bigint NOT NULL DEFAULT 0,
    PRIMARY KEY (issue_id, environment)
);
CREATE INDEX issue_environments_env_idx ON errors.issue_environments (environment, last_seen DESC);

CREATE TABLE errors.events (
    id uuid PRIMARY KEY DEFAULT uuidv7(),
    project_id uuid NOT NULL REFERENCES tenancy.projects (id) ON DELETE CASCADE,
    issue_id uuid NOT NULL REFERENCES errors.issues (id) ON DELETE CASCADE,
    event_id uuid NOT NULL, -- the SDK's event ID
    timestamp timestamptz NOT NULL, -- when it happened (SDK clock, clamped)
    received_at timestamptz NOT NULL DEFAULT now(),
    environment text NOT NULL DEFAULT '',
    release text NOT NULL DEFAULT '',
    level text NOT NULL,
    data jsonb NOT NULL, -- the normalized event (model.go Event)
    UNIQUE (project_id, event_id)
);
CREATE INDEX events_issue_idx ON errors.events (issue_id, timestamp DESC);
CREATE INDEX events_project_idx ON errors.events (project_id, timestamp DESC);
CREATE INDEX events_received_idx ON errors.events (received_at); -- retention

CREATE TABLE errors.releases (
    project_id uuid NOT NULL REFERENCES tenancy.projects (id) ON DELETE CASCADE,
    version text NOT NULL,
    first_seen timestamptz NOT NULL,
    last_seen timestamptz NOT NULL,
    event_count bigint NOT NULL DEFAULT 0,
    PRIMARY KEY (project_id, version)
);
