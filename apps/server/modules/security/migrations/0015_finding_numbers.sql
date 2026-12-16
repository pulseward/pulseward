-- Findings get a per-project number for their short ID (<PROJECT>-SEC-<n>, kernel.ShortID), assigned
-- from finding_counters when a finding is inserted, never reused or renumbered. Existing findings are
-- numbered in the order they were created.
CREATE TABLE security.finding_counters (
    project_id uuid PRIMARY KEY REFERENCES tenancy.projects (id) ON DELETE CASCADE,
    last_number bigint NOT NULL
);

ALTER TABLE security.findings ADD COLUMN number bigint;

UPDATE security.findings f SET number = n.rn
FROM (SELECT id, row_number() OVER (PARTITION BY project_id ORDER BY created_at, id) AS rn FROM security.findings) n
WHERE f.id = n.id;

INSERT INTO security.finding_counters (project_id, last_number)
SELECT project_id, max(number) FROM security.findings GROUP BY project_id;

ALTER TABLE security.findings ALTER COLUMN number SET NOT NULL;
CREATE UNIQUE INDEX findings_number_idx ON security.findings (project_id, number);
