CREATE SCHEMA usage;

-- Metered usage per organization, project, module, unit and calendar month (UTC), flushed in
-- batches by every instance (upsert adds). No foreign keys: a deleted project's usage still
-- counts toward its org's month, and rows of a deleted org are never read again.
CREATE TABLE usage.counters (
    org_id uuid NOT NULL,
    month date NOT NULL, -- first day of the month
    module text NOT NULL,
    unit text NOT NULL,
    project_id uuid NOT NULL,
    value bigint NOT NULL DEFAULT 0,
    PRIMARY KEY (org_id, month, module, unit, project_id)
);
CREATE INDEX counters_month_idx ON usage.counters (month);

-- Per organization and module: the monthly quota (errors and security: events, observe: bytes of
-- logs, traces and metrics together, uptime: monitors) and the retention in days, both set by an
-- instance admin. NULL = unlimited / the global retention.
CREATE TABLE usage.limits (
    org_id uuid NOT NULL REFERENCES tenancy.organizations (id) ON DELETE CASCADE,
    module text NOT NULL,
    quota bigint CHECK (quota >= 0),
    retention_days integer CHECK (retention_days >= 1),
    updated_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (org_id, module)
);
