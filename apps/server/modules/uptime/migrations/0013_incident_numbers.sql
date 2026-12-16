-- Incidents get a per-project number for their short ID (<PROJECT>-INC-<n>, kernel.ShortID), assigned
-- from incident_counters when an incident opens, never reused or renumbered. Existing incidents are
-- numbered in the order they started.
CREATE TABLE uptime.incident_counters (
    project_id uuid PRIMARY KEY REFERENCES tenancy.projects (id) ON DELETE CASCADE,
    last_number bigint NOT NULL
);

ALTER TABLE uptime.incidents ADD COLUMN number bigint;

UPDATE uptime.incidents i SET number = n.rn
FROM (SELECT id, row_number() OVER (PARTITION BY project_id ORDER BY started_at, id) AS rn FROM uptime.incidents) n
WHERE i.id = n.id;

INSERT INTO uptime.incident_counters (project_id, last_number)
SELECT project_id, max(number) FROM uptime.incidents GROUP BY project_id;

ALTER TABLE uptime.incidents ALTER COLUMN number SET NOT NULL;
CREATE UNIQUE INDEX incidents_number_idx ON uptime.incidents (project_id, number);
