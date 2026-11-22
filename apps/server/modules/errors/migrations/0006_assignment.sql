-- An issue can be assigned to one member who can see the project.
ALTER TABLE errors.issues ADD COLUMN assignee_id uuid REFERENCES auth.users (id) ON DELETE SET NULL;
CREATE INDEX issues_assignee_idx ON errors.issues (project_id, assignee_id) WHERE assignee_id IS NOT NULL;
