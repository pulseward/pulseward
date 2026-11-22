CREATE SCHEMA audit;

-- org_id/project_id carry no foreign keys on purpose: the log outlives deleted tenants.
CREATE TABLE audit.events (
    id uuid PRIMARY KEY DEFAULT uuidv7(),
    org_id uuid,
    project_id uuid,
    actor_type text NOT NULL, -- user, key, system
    actor_id text NOT NULL DEFAULT '',
    action text NOT NULL,
    target_type text NOT NULL DEFAULT '',
    target_id text NOT NULL DEFAULT '',
    meta jsonb NOT NULL DEFAULT '{}',
    ip text NOT NULL DEFAULT '',
    user_agent text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX events_org_created_idx ON audit.events (org_id, created_at DESC, id DESC);
