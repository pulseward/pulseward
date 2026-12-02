-- Comments on incidents (Markdown), deleted with the incident.
CREATE TABLE uptime.incident_comments (
    id uuid PRIMARY KEY DEFAULT uuidv7(),
    incident_id uuid NOT NULL REFERENCES uptime.incidents (id) ON DELETE CASCADE,
    project_id uuid NOT NULL REFERENCES tenancy.projects (id) ON DELETE CASCADE,
    user_id uuid REFERENCES auth.users (id) ON DELETE SET NULL,
    body text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX incident_comments_incident_idx ON uptime.incident_comments (incident_id, created_at);
