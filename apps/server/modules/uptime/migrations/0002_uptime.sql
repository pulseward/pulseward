-- Uptime monitoring. See uptime.go for the scheduler and the state machine.

CREATE TABLE uptime.monitors (
    id uuid PRIMARY KEY DEFAULT uuidv7(),
    project_id uuid NOT NULL REFERENCES tenancy.projects (id) ON DELETE CASCADE,
    -- Slugs at the last save, for dashboard links in alerts sent by the scheduler (no request
    -- context there). A later rename leaves old links until the monitor is saved again.
    org_slug text NOT NULL,
    project_slug text NOT NULL,
    name text NOT NULL,
    type text NOT NULL CHECK (type IN ('http', 'tcp', 'dns', 'tls', 'heartbeat')),
    config jsonb NOT NULL DEFAULT '{}', -- type-specific settings (checks.go); header values sealed
    interval_s integer NOT NULL, -- check interval; heartbeat: expected period (0 with a cron schedule)
    timeout_s integer NOT NULL,
    retries integer NOT NULL DEFAULT 0, -- failed checks in a row tolerated before the monitor is down
    paused boolean NOT NULL DEFAULT false,
    heartbeat_token text UNIQUE, -- push URL token (heartbeat monitors); a capability like a public DSN key
    status text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'up', 'down', 'degraded')),
    status_since timestamptz NOT NULL DEFAULT now(),
    fail_streak integer NOT NULL DEFAULT 0,
    last_check_at timestamptz,
    last_response_ms integer,
    last_message text NOT NULL DEFAULT '',
    tls_expires_at timestamptz,
    last_ping_at timestamptz,
    last_start_at timestamptz, -- heartbeat /start, for the run time of the next ping
    -- Scheduler: due when next_check_at <= now(); a worker holds the monitor while lease_until is in
    -- the future (no overlapping checks, also across instances). Heartbeats: next_check_at is the
    -- deadline of the next ping.
    next_check_at timestamptz NOT NULL DEFAULT now(),
    lease_until timestamptz,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX monitors_due_idx ON uptime.monitors (next_check_at) WHERE NOT paused;
CREATE INDEX monitors_project_idx ON uptime.monitors (project_id, name);

-- One row per check, partitioned by day (check_results_pYYYYMMDD, UTC), dropped after
-- PULSEWARD_UPTIME_RETENTION_DAYS. status: 0 down, 1 up, 2 degraded. message only when not up.
-- No foreign key (RI per row on a partitioned table); rows of a deleted monitor are unreachable
-- (every query joins monitors) and leave with retention.
CREATE TABLE uptime.check_results (
    monitor_id uuid NOT NULL,
    checked_at timestamptz NOT NULL,
    status smallint NOT NULL,
    response_ms integer,
    message text
) PARTITION BY RANGE (checked_at);
CREATE INDEX check_results_monitor_idx ON uptime.check_results (monitor_id, checked_at DESC);

-- Per monitor and UTC day: counters updated with every check, percentiles recomputed by the
-- housekeeping loop for today and yesterday. Kept 400 days (status page bars, 90-day uptime).
CREATE TABLE uptime.daily_stats (
    monitor_id uuid NOT NULL REFERENCES uptime.monitors (id) ON DELETE CASCADE,
    day date NOT NULL,
    up integer NOT NULL DEFAULT 0,
    down integer NOT NULL DEFAULT 0,
    degraded integer NOT NULL DEFAULT 0,
    sum_ms bigint NOT NULL DEFAULT 0,
    timed integer NOT NULL DEFAULT 0, -- checks with a response time
    p50_ms integer,
    p95_ms integer,
    p99_ms integer,
    PRIMARY KEY (monitor_id, day)
);

-- A monitor is down or degraded from started_at to resolved_at. At most one open per monitor.
CREATE TABLE uptime.incidents (
    id uuid PRIMARY KEY DEFAULT uuidv7(),
    project_id uuid NOT NULL REFERENCES tenancy.projects (id) ON DELETE CASCADE,
    monitor_id uuid NOT NULL REFERENCES uptime.monitors (id) ON DELETE CASCADE,
    kind text NOT NULL CHECK (kind IN ('down', 'degraded')),
    cause text NOT NULL,
    started_at timestamptz NOT NULL,
    resolved_at timestamptz
);
CREATE UNIQUE INDEX incidents_open_idx ON uptime.incidents (monitor_id) WHERE resolved_at IS NULL;
CREATE INDEX incidents_project_idx ON uptime.incidents (project_id, started_at DESC);
CREATE INDEX incidents_monitor_idx ON uptime.incidents (monitor_id, started_at DESC);

-- Webhook channels of a project; every enabled channel gets every alert of the project's monitors.
CREATE TABLE uptime.alert_channels (
    id uuid PRIMARY KEY DEFAULT uuidv7(),
    project_id uuid NOT NULL REFERENCES tenancy.projects (id) ON DELETE CASCADE,
    name text NOT NULL,
    type text NOT NULL,
    host text NOT NULL, -- shown instead of the URL
    url text NOT NULL, -- AES-GCM sealed under PULSEWARD_SECRET_KEY, never returned
    enabled boolean NOT NULL DEFAULT true,
    remind_minutes integer NOT NULL DEFAULT 0, -- 0 = no reminders while down
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX alert_channels_project_idx ON uptime.alert_channels (project_id);

-- Outbox: one row per channel and alert, sent by the delivery worker. Kept 7 days.
CREATE TABLE uptime.alert_deliveries (
    id uuid PRIMARY KEY DEFAULT uuidv7(),
    project_id uuid NOT NULL REFERENCES tenancy.projects (id) ON DELETE CASCADE,
    channel_id uuid NOT NULL REFERENCES uptime.alert_channels (id) ON DELETE CASCADE,
    monitor_id uuid REFERENCES uptime.monitors (id) ON DELETE SET NULL,
    incident_id uuid REFERENCES uptime.incidents (id) ON DELETE SET NULL,
    event text NOT NULL CHECK (event IN ('down', 'degraded', 'up', 'reminder')),
    channel_type text NOT NULL,
    channel_host text NOT NULL,
    payload jsonb NOT NULL, -- notify.Message
    status text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'sent', 'failed')),
    attempts integer NOT NULL DEFAULT 0,
    next_attempt_at timestamptz NOT NULL DEFAULT now(),
    last_error text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT now(),
    sent_at timestamptz
);
CREATE INDEX alert_deliveries_due_idx ON uptime.alert_deliveries (next_attempt_at) WHERE status = 'pending';
CREATE INDEX alert_deliveries_project_idx ON uptime.alert_deliveries (project_id, created_at DESC);
CREATE INDEX alert_deliveries_incident_idx ON uptime.alert_deliveries (incident_id, channel_id, created_at DESC);
CREATE INDEX alert_deliveries_created_idx ON uptime.alert_deliveries (created_at);

-- During a window alerts are suppressed for the listed monitors (empty = all of the project).
CREATE TABLE uptime.maintenance_windows (
    id uuid PRIMARY KEY DEFAULT uuidv7(),
    project_id uuid NOT NULL REFERENCES tenancy.projects (id) ON DELETE CASCADE,
    title text NOT NULL,
    starts_at timestamptz NOT NULL,
    ends_at timestamptz NOT NULL,
    monitor_ids uuid[] NOT NULL DEFAULT '{}',
    created_at timestamptz NOT NULL DEFAULT now(),
    CHECK (ends_at > starts_at)
);
CREATE INDEX maintenance_project_idx ON uptime.maintenance_windows (project_id, ends_at);

-- Public status pages at /status/{slug}. Only what is chosen here is public.
CREATE TABLE uptime.status_pages (
    id uuid PRIMARY KEY DEFAULT uuidv7(),
    project_id uuid NOT NULL REFERENCES tenancy.projects (id) ON DELETE CASCADE,
    slug text NOT NULL UNIQUE,
    title text NOT NULL,
    description text NOT NULL DEFAULT '',
    logo_url text NOT NULL DEFAULT '',
    published boolean NOT NULL DEFAULT false,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX status_pages_project_idx ON uptime.status_pages (project_id);

CREATE TABLE uptime.status_page_monitors (
    page_id uuid NOT NULL REFERENCES uptime.status_pages (id) ON DELETE CASCADE,
    monitor_id uuid NOT NULL REFERENCES uptime.monitors (id) ON DELETE CASCADE,
    group_name text NOT NULL DEFAULT '',
    display_name text NOT NULL, -- the public name
    position integer NOT NULL,
    PRIMARY KEY (page_id, monitor_id)
);

-- Incidents and announcements written for a status page, with their updates.
CREATE TABLE uptime.status_posts (
    id uuid PRIMARY KEY DEFAULT uuidv7(),
    page_id uuid NOT NULL REFERENCES uptime.status_pages (id) ON DELETE CASCADE,
    title text NOT NULL,
    impact text NOT NULL CHECK (impact IN ('none', 'minor', 'major', 'maintenance')), -- none = announcement
    created_at timestamptz NOT NULL DEFAULT now(),
    resolved_at timestamptz
);
CREATE INDEX status_posts_page_idx ON uptime.status_posts (page_id, created_at DESC);

CREATE TABLE uptime.status_post_updates (
    id uuid PRIMARY KEY DEFAULT uuidv7(),
    post_id uuid NOT NULL REFERENCES uptime.status_posts (id) ON DELETE CASCADE,
    status text NOT NULL CHECK (status IN ('investigating', 'identified', 'monitoring', 'resolved', 'update')),
    body text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX status_post_updates_post_idx ON uptime.status_post_updates (post_id, created_at);
