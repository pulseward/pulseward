-- Alert rules: when an issue is new, regresses (resolved -> unresolved) or gets more than
-- freq_count events in freq_minutes, send to the rule's webhook targets.
CREATE TABLE errors.alert_rules (
    id uuid PRIMARY KEY DEFAULT uuidv7(),
    project_id uuid NOT NULL REFERENCES tenancy.projects (id) ON DELETE CASCADE,
    name text NOT NULL,
    enabled boolean NOT NULL DEFAULT true,
    on_new boolean NOT NULL DEFAULT false,
    on_regression boolean NOT NULL DEFAULT false,
    freq_count integer, -- NULL = no frequency trigger
    freq_minutes integer,
    environment text NOT NULL DEFAULT '', -- '' = any
    min_level text NOT NULL DEFAULT '', -- '' = any
    cooldown_minutes integer NOT NULL DEFAULT 30,
    -- [{id, type, host, url}]: url is AES-GCM sealed under PULSEWARD_SECRET_KEY (base64), host is
    -- shown in the dashboard instead.
    targets jsonb NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    CHECK ((freq_count IS NULL) = (freq_minutes IS NULL))
);
CREATE INDEX alert_rules_project_idx ON errors.alert_rules (project_id);

-- When a rule last fired for an issue: at most one alert per rule and issue per cooldown.
CREATE TABLE errors.alert_state (
    rule_id uuid NOT NULL REFERENCES errors.alert_rules (id) ON DELETE CASCADE,
    issue_id uuid NOT NULL REFERENCES errors.issues (id) ON DELETE CASCADE,
    fired_at timestamptz NOT NULL,
    PRIMARY KEY (rule_id, issue_id)
);

-- Outbox: one row per target, written in the ingest transaction, sent by the worker. Kept 7 days.
CREATE TABLE errors.alert_deliveries (
    id uuid PRIMARY KEY DEFAULT uuidv7(),
    project_id uuid NOT NULL REFERENCES tenancy.projects (id) ON DELETE CASCADE,
    rule_id uuid REFERENCES errors.alert_rules (id) ON DELETE CASCADE, -- NULL for a test of an unsaved rule
    issue_id uuid REFERENCES errors.issues (id) ON DELETE SET NULL,
    target_id text NOT NULL,
    target_type text NOT NULL,
    target_host text NOT NULL,
    trigger text NOT NULL CHECK (trigger IN ('new', 'regression', 'frequency', 'test')),
    payload jsonb NOT NULL, -- the generic payload; formatted per target type when sent
    status text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'sent', 'failed')),
    attempts integer NOT NULL DEFAULT 0,
    next_attempt_at timestamptz NOT NULL DEFAULT now(),
    last_error text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT now(),
    sent_at timestamptz
);
CREATE INDEX alert_deliveries_due_idx ON errors.alert_deliveries (next_attempt_at) WHERE status = 'pending';
CREATE INDEX alert_deliveries_project_idx ON errors.alert_deliveries (project_id, created_at DESC);
CREATE INDEX alert_deliveries_created_idx ON errors.alert_deliveries (created_at); -- history cleanup
