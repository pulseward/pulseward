-- User feedback (feedback.go): the feedback widget, user_report items and the crash report dialog.
-- event_id links to errors.events (not a foreign key: the report may arrive before its event).
CREATE TABLE errors.user_reports (
    id uuid PRIMARY KEY DEFAULT uuidv7(),
    project_id uuid NOT NULL REFERENCES tenancy.projects (id) ON DELETE CASCADE,
    event_id uuid,
    name text NOT NULL DEFAULT '',
    email text NOT NULL DEFAULT '',
    comments text NOT NULL,
    url text NOT NULL DEFAULT '',
    source text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX user_reports_project_idx ON errors.user_reports (project_id, created_at DESC);
CREATE INDEX user_reports_event_idx ON errors.user_reports (project_id, event_id) WHERE event_id IS NOT NULL;
CREATE INDEX user_reports_created_idx ON errors.user_reports (created_at); -- retention
