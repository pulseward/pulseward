-- Product module IDs hidden in the dashboard for the whole org, or for one project (hiding only:
-- ingest and APIs keep working).
ALTER TABLE tenancy.organizations ADD COLUMN disabled_modules text[] NOT NULL DEFAULT '{}';
ALTER TABLE tenancy.projects ADD COLUMN disabled_modules text[] NOT NULL DEFAULT '{}';
