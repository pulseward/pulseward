-- The grouping fingerprint each event arrived with, so a merged issue can be split again (unmerge,
-- merge.go). Events of issues that were never merged get their issue's fingerprint; events of
-- issues merged before this migration stay NULL: which merged issue they came from is unknown, so
-- they cannot be split off and stay with the issue they were merged into.
ALTER TABLE errors.events ADD COLUMN fingerprint bytea;

UPDATE errors.events e SET fingerprint = i.fingerprint FROM errors.issues i
WHERE e.issue_id = i.id AND NOT EXISTS (SELECT 1 FROM errors.issue_aliases a WHERE a.issue_id = i.id);
