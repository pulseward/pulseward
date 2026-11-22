-- Alert rules on log, span and metric queries, evaluated every minute by Module.Run (alerts.go),
-- and their webhook deliveries (an outbox, sent by the delivery worker).
CREATE TABLE observe.alert_rules (
    id uuid PRIMARY KEY DEFAULT uuidv7(),
    project_id uuid NOT NULL REFERENCES tenancy.projects (id) ON DELETE CASCADE,
    -- Slugs for payload links, refreshed on every save (the module never reads tenancy tables).
    org_slug text NOT NULL,
    project_slug text NOT NULL,
    name text NOT NULL,
    enabled boolean NOT NULL DEFAULT true,
    signal text NOT NULL CHECK (signal IN ('logs', 'spans', 'metrics')),
    filters text NOT NULL DEFAULT '', -- the list page's query string (q, severity, service, attr, env, ...)
    metric text NOT NULL DEFAULT '', -- metrics: metric name
    agg text NOT NULL DEFAULT 'count', -- logs: count; spans: count|errors|error_rate|p95; metrics: an aggregation of the metric
    op text NOT NULL CHECK (op IN ('>', '>=', '<', '<=')),
    threshold double precision NOT NULL,
    window_minutes int NOT NULL CHECK (window_minutes BETWEEN 1 AND 1440),
    cooldown_minutes int NOT NULL DEFAULT 30 CHECK (cooldown_minutes BETWEEN 1 AND 10080),
    targets jsonb NOT NULL DEFAULT '[]', -- [{id, type, host, url (sealed)}]
    state text NOT NULL DEFAULT 'ok' CHECK (state IN ('ok', 'firing', 'error')),
    last_value double precision,
    last_error text NOT NULL DEFAULT '',
    last_eval_at timestamptz,
    last_fired_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX alert_rules_project_idx ON observe.alert_rules (project_id);
CREATE INDEX alert_rules_due_idx ON observe.alert_rules (last_eval_at) WHERE enabled;

CREATE TABLE observe.alert_deliveries (
    id uuid PRIMARY KEY DEFAULT uuidv7(),
    project_id uuid NOT NULL REFERENCES tenancy.projects (id) ON DELETE CASCADE,
    rule_id uuid REFERENCES observe.alert_rules (id) ON DELETE SET NULL,
    target_id text NOT NULL,
    target_type text NOT NULL,
    target_host text NOT NULL,
    event text NOT NULL, -- observe.alert.firing | observe.alert.resolved | test
    payload jsonb NOT NULL,
    status text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'sent', 'failed')),
    attempts int NOT NULL DEFAULT 0,
    next_attempt_at timestamptz NOT NULL DEFAULT now(),
    last_error text NOT NULL DEFAULT '',
    sent_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX alert_deliveries_due_idx ON observe.alert_deliveries (next_attempt_at) WHERE status = 'pending';
CREATE INDEX alert_deliveries_rule_idx ON observe.alert_deliveries (rule_id, created_at DESC);
