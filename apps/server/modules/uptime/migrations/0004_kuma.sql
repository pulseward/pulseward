-- Uptime Kuma parity: more monitor types, retry interval, resend, upside down, groups, tags,
-- per-monitor channels, badges, certificate details, push pings, recurring maintenance.

ALTER TABLE uptime.monitors DROP CONSTRAINT monitors_type_check;
ALTER TABLE uptime.monitors ADD CONSTRAINT monitors_type_check CHECK (type IN ('http', 'tcp', 'dns', 'tls', 'heartbeat', 'ping', 'grpc',
    'websocket', 'postgres', 'mysql', 'redis', 'smtp', 'group'));
ALTER TABLE uptime.monitors
    ADD COLUMN description text NOT NULL DEFAULT '',
    -- A group monitor (type group) shows the worst status of its children; it runs no checks.
    ADD COLUMN parent_id uuid REFERENCES uptime.monitors (id) ON DELETE SET NULL,
    ADD COLUMN tags text[] NOT NULL DEFAULT '{}', -- names; colours in uptime.tags
    ADD COLUMN retry_interval_s integer NOT NULL DEFAULT 0, -- delay between tolerated failures; 0 = min(interval, 20 s)
    ADD COLUMN resend_every integer NOT NULL DEFAULT 0, -- repeat the down alert every N down checks; 0 = off
    ADD COLUMN upside_down boolean NOT NULL DEFAULT false, -- reachable = down
    ADD COLUMN channel_ids text[], -- core/notify channels; NULL = the project's alert rule
    ADD COLUMN badge_token text UNIQUE, -- public SVG badges; NULL = off
    ADD COLUMN tls_info jsonb; -- the certificate of the last check that saw one (checks.go tlsInfo)
CREATE INDEX monitors_parent_idx ON uptime.monitors (parent_id) WHERE parent_id IS NOT NULL;
-- Group monitors are never due.
UPDATE uptime.monitors SET next_check_at = '9999-12-31' WHERE type = 'group';

-- Tag colours of an org (monitors.tags holds the names).
CREATE TABLE uptime.tags (
    org_id uuid NOT NULL REFERENCES tenancy.organizations (id) ON DELETE CASCADE,
    name text NOT NULL,
    color text NOT NULL, -- #rrggbb
    PRIMARY KEY (org_id, name)
);

ALTER TABLE uptime.daily_stats ADD COLUMN min_ms integer, ADD COLUMN max_ms integer;

-- Push pings (heartbeat monitors): every received start, success, fail and log ping with its
-- message and a bounded body (first 10 KB). Kept for the retention period, at most 1000 per monitor.
CREATE TABLE uptime.pings (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    monitor_id uuid NOT NULL REFERENCES uptime.monitors (id) ON DELETE CASCADE,
    received_at timestamptz NOT NULL DEFAULT now(),
    kind text NOT NULL CHECK (kind IN ('success', 'start', 'fail', 'log')),
    exit_code smallint,
    duration_ms integer, -- since the matching /start
    message text NOT NULL DEFAULT '',
    body text NOT NULL DEFAULT '',
    method text NOT NULL DEFAULT 'GET'
);
CREATE INDEX pings_monitor_idx ON uptime.pings (monitor_id, received_at DESC);

-- Maintenance: once (starts_at..ends_at), recurring (cron in a time zone, duration_minutes, valid
-- between starts_at and ends_at) or manual (active until switched off). occ_start/occ_end hold the
-- current or next occurrence; "in maintenance" is occ_start <= now() < occ_end.
ALTER TABLE uptime.maintenance_windows
    ADD COLUMN mode text NOT NULL DEFAULT 'once' CHECK (mode IN ('once', 'recurring', 'manual')),
    ADD COLUMN cron text NOT NULL DEFAULT '',
    ADD COLUMN timezone text NOT NULL DEFAULT 'UTC',
    ADD COLUMN duration_minutes integer NOT NULL DEFAULT 0,
    ADD COLUMN description text NOT NULL DEFAULT '',
    ADD COLUMN occ_start timestamptz,
    ADD COLUMN occ_end timestamptz;
UPDATE uptime.maintenance_windows SET occ_start = starts_at, occ_end = ends_at;
CREATE INDEX maintenance_occ_idx ON uptime.maintenance_windows (project_id, occ_end);

ALTER TABLE uptime.status_pages
    ADD COLUMN footer text NOT NULL DEFAULT '',
    ADD COLUMN show_cert_expiry boolean NOT NULL DEFAULT false;
