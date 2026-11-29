-- An incident can be taken by one member who can see the project ("I'm on it"). Display only:
-- alerts and reminders are sent as before.
ALTER TABLE uptime.incidents ADD COLUMN assignee_id uuid REFERENCES auth.users (id) ON DELETE SET NULL;
CREATE INDEX incidents_assignee_idx ON uptime.incidents (assignee_id) WHERE assignee_id IS NOT NULL AND resolved_at IS NULL;
