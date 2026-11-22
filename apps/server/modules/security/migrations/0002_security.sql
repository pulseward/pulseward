-- Security events from the security SDK (or any HTTP client), partitioned by day on timestamp
-- (events_pYYYYMMDD, UTC), created ahead and dropped after PULSEWARD_SECURITY_RETENTION_DAYS by
-- Module.Run (partitions.go). No foreign keys on the partitioned table (ingest throughput); rows
-- of a deleted project are unreachable and leave with retention.
--
-- The client IP is stored as ip_hash (HMAC-SHA256 under a key derived from PULSEWARD_SECRET_KEY,
-- 32 hex) always, and raw in ip only with PULSEWARD_SECURITY_STORE_IP=true. Findings and block
-- actions keep the raw IP of their subject: acting on it needs it.
CREATE TABLE security.events (
    org_id uuid NOT NULL, -- detection correlates across the projects (apps) of an organization
    project_id uuid NOT NULL,
    id uuid NOT NULL, -- client generated: a resent event is stored once
    timestamp timestamptz NOT NULL,
    received_at timestamptz NOT NULL DEFAULT now(),
    type text NOT NULL,
    outcome text NOT NULL DEFAULT '', -- succeeded | failed | denied | blocked | detected | ''
    severity text NOT NULL DEFAULT 'info', -- info | low | medium | high | critical
    actor_id text NOT NULL DEFAULT '',
    email_hash text NOT NULL DEFAULT '', -- SHA-256 hex of the trimmed, lowercased email (hashed by the SDK)
    ip inet,
    ip_hash text NOT NULL DEFAULT '',
    country text NOT NULL DEFAULT '', -- ISO 3166-1 alpha-2 from clientinfo
    client jsonb NOT NULL DEFAULT '{}', -- clientinfo (geo, browser, OS, device) without the IP
    method text NOT NULL DEFAULT '',
    route text NOT NULL DEFAULT '',
    status integer,
    service text NOT NULL DEFAULT '',
    environment text NOT NULL DEFAULT '',
    attributes jsonb NOT NULL DEFAULT '{}',
    PRIMARY KEY (project_id, id, timestamp)
) PARTITION BY RANGE (timestamp);
CREATE INDEX events_time_idx ON security.events (project_id, timestamp DESC, id DESC);
CREATE INDEX events_ip_idx ON security.events (org_id, ip_hash, timestamp) WHERE ip_hash <> '';
CREATE INDEX events_email_idx ON security.events (org_id, email_hash, timestamp) WHERE email_hash <> '';
CREATE INDEX events_actor_idx ON security.events (org_id, actor_id, timestamp) WHERE actor_id <> '';

-- Findings: what a detection rule raised for one subject (an IP or an account). One open or
-- acknowledged finding per (org, rule, subject): new matches update it.
CREATE TABLE security.findings (
    id uuid PRIMARY KEY DEFAULT uuidv7(),
    org_id uuid NOT NULL REFERENCES tenancy.organizations (id) ON DELETE CASCADE,
    project_id uuid NOT NULL REFERENCES tenancy.projects (id) ON DELETE CASCADE, -- of the triggering event
    rule text NOT NULL,
    severity text NOT NULL,
    title text NOT NULL,
    subject_kind text NOT NULL CHECK (subject_kind IN ('ip', 'account')),
    subject text NOT NULL, -- ip_hash or account (actor id or email hash)
    ip text NOT NULL DEFAULT '', -- raw IP of an ip subject, to act on it
    country text NOT NULL DEFAULT '',
    projects uuid[] NOT NULL DEFAULT '{}', -- every project with matching events
    details jsonb NOT NULL DEFAULT '{}', -- rule specific: measured value, limit, window
    status text NOT NULL DEFAULT 'open' CHECK (status IN ('open', 'acknowledged', 'resolved', 'false_positive')),
    assignee_id uuid REFERENCES auth.users (id) ON DELETE SET NULL,
    event_count integer NOT NULL DEFAULT 0,
    first_seen timestamptz NOT NULL,
    last_seen timestamptz NOT NULL,
    status_changed_at timestamptz NOT NULL DEFAULT now(),
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX findings_active_idx ON security.findings (org_id, rule, subject_kind, subject) WHERE status IN ('open', 'acknowledged');
CREATE INDEX findings_subject_idx ON security.findings (org_id, subject_kind, subject, status_changed_at DESC);
CREATE INDEX findings_list_idx ON security.findings (project_id, last_seen DESC, id DESC);

-- Evidence: snapshots of the events that matched (the API event shape), so a finding keeps its
-- evidence after the events are dropped by retention. At most 200 per finding.
CREATE TABLE security.finding_events (
    finding_id uuid NOT NULL REFERENCES security.findings (id) ON DELETE CASCADE,
    event_id uuid NOT NULL,
    project_id uuid NOT NULL,
    timestamp timestamptz NOT NULL,
    event jsonb NOT NULL,
    PRIMARY KEY (finding_id, event_id)
);

-- Policy per project, pulled by the SDKs (GET /ingest/security/v1/policy).
CREATE TABLE security.policies (
    project_id uuid PRIMARY KEY REFERENCES tenancy.projects (id) ON DELETE CASCADE,
    mode text NOT NULL DEFAULT 'monitor' CHECK (mode IN ('monitor', 'enforce')),
    rules jsonb NOT NULL DEFAULT '{}', -- overrides of the built-in rule defaults
    auto_block boolean NOT NULL DEFAULT false, -- block the subject of new high/critical findings (enforce only)
    auto_block_minutes integer NOT NULL DEFAULT 60,
    version bigint NOT NULL DEFAULT 1,
    updated_at timestamptz NOT NULL DEFAULT now()
);

-- Response actions, manual or automatic. Active block/allow/step_up actions (not revoked, not
-- expired) are the policy's lists; lock_suggested only records the recommendation.
CREATE TABLE security.actions (
    id uuid PRIMARY KEY DEFAULT uuidv7(),
    project_id uuid NOT NULL REFERENCES tenancy.projects (id) ON DELETE CASCADE,
    finding_id uuid REFERENCES security.findings (id) ON DELETE SET NULL,
    type text NOT NULL CHECK (type IN ('block', 'allow', 'step_up', 'lock_suggested')),
    kind text NOT NULL CHECK (kind IN ('ip', 'cidr', 'account')),
    value text NOT NULL,
    reason text NOT NULL DEFAULT '',
    automatic boolean NOT NULL DEFAULT false,
    expires_at timestamptz, -- NULL = until revoked
    created_by uuid REFERENCES auth.users (id) ON DELETE SET NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    revoked_at timestamptz,
    revoked_by uuid REFERENCES auth.users (id) ON DELETE SET NULL
);
CREATE INDEX actions_project_idx ON security.actions (project_id, created_at DESC);
CREATE INDEX actions_finding_idx ON security.actions (finding_id) WHERE finding_id IS NOT NULL;

-- Alert rules: new findings at or above min_severity go to the rule's webhook targets.
CREATE TABLE security.alert_rules (
    id uuid PRIMARY KEY DEFAULT uuidv7(),
    project_id uuid NOT NULL REFERENCES tenancy.projects (id) ON DELETE CASCADE,
    name text NOT NULL,
    enabled boolean NOT NULL DEFAULT true,
    min_severity text NOT NULL DEFAULT 'medium',
    -- [{id, type, host, url}]: url is AES-GCM sealed under PULSEWARD_SECRET_KEY, never returned.
    targets jsonb NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX alert_rules_project_idx ON security.alert_rules (project_id);

-- Outbox: one row per target, sent by the worker (alert.go). Kept 7 days.
CREATE TABLE security.alert_deliveries (
    id uuid PRIMARY KEY DEFAULT uuidv7(),
    project_id uuid NOT NULL REFERENCES tenancy.projects (id) ON DELETE CASCADE,
    rule_id uuid REFERENCES security.alert_rules (id) ON DELETE CASCADE,
    finding_id uuid REFERENCES security.findings (id) ON DELETE SET NULL,
    target_id text NOT NULL,
    target_type text NOT NULL,
    target_host text NOT NULL,
    trigger text NOT NULL CHECK (trigger IN ('finding', 'test')),
    payload jsonb NOT NULL,
    status text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'sent', 'failed')),
    attempts integer NOT NULL DEFAULT 0,
    next_attempt_at timestamptz NOT NULL DEFAULT now(),
    last_error text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT now(),
    sent_at timestamptz
);
CREATE INDEX alert_deliveries_due_idx ON security.alert_deliveries (next_attempt_at) WHERE status = 'pending';
CREATE INDEX alert_deliveries_project_idx ON security.alert_deliveries (project_id, created_at DESC);
