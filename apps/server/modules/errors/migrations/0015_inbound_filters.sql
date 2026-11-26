-- Automatic reopen marker (search is:regressed, regression alerts): set when an event or a met
-- ignore condition returns the issue to unresolved, cleared by every status change of a user.
-- status_changed_by IS NULL also meant a deleted user (ON DELETE SET NULL).
ALTER TABLE errors.issues
    ADD COLUMN auto_reopened boolean NOT NULL DEFAULT false,
    -- Per-issue hourly cap (ingest_store.go): events in the current UTC hour, stored or not, and
    -- events counted but not stored because the hour's cap was reached.
    ADD COLUMN hour_start timestamptz,
    ADD COLUMN hour_events integer NOT NULL DEFAULT 0,
    ADD COLUMN sampled_events bigint NOT NULL DEFAULT 0;

UPDATE errors.issues i SET auto_reopened = true
WHERE i.status = 'unresolved' AND (SELECT a.kind FROM errors.issue_activity a WHERE a.issue_id = i.id
    ORDER BY a.created_at DESC LIMIT 1) IN ('regression', 'unignored');

-- Inbound filters per project (filters.go). A project without a row uses the defaults
-- (browser extensions and web crawlers on); projects that already received events keep
-- receiving everything until someone changes their filters.
CREATE TABLE errors.inbound_filters (
    project_id uuid PRIMARY KEY REFERENCES tenancy.projects (id) ON DELETE CASCADE,
    localhost boolean NOT NULL DEFAULT false,
    browser_extensions boolean NOT NULL DEFAULT true,
    legacy_browsers boolean NOT NULL DEFAULT false,
    web_crawlers boolean NOT NULL DEFAULT true,
    error_messages text[] NOT NULL DEFAULT '{}', -- globs
    releases text[] NOT NULL DEFAULT '{}', -- globs
    updated_at timestamptz NOT NULL DEFAULT now()
);
INSERT INTO errors.inbound_filters (project_id, browser_extensions, web_crawlers)
SELECT DISTINCT project_id, false, false FROM errors.issues; -- issues cascade with their project, counters may outlive it

-- Filtered (dropped) events per project, filter and UTC day; kept for the retention period.
CREATE TABLE errors.filter_stats (
    project_id uuid NOT NULL REFERENCES tenancy.projects (id) ON DELETE CASCADE,
    day date NOT NULL,
    filter text NOT NULL,
    count bigint NOT NULL,
    PRIMARY KEY (project_id, day, filter)
);
