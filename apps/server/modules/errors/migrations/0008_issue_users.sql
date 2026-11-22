-- Affected users per issue: one row per distinct user (SHA-256 of the first of user id, email,
-- username, IP), counted into issues.user_count. Kept as long as the issue, not trimmed by event
-- retention: the count is "since first seen".
CREATE TABLE errors.issue_users (
    issue_id uuid NOT NULL REFERENCES errors.issues (id) ON DELETE CASCADE,
    user_key bytea NOT NULL,
    PRIMARY KEY (issue_id, user_key)
);
ALTER TABLE errors.issues ADD COLUMN user_count bigint NOT NULL DEFAULT 0;

INSERT INTO errors.issue_users (issue_id, user_key)
SELECT DISTINCT issue_id, sha256(convert_to(k, 'UTF8')) FROM (
    SELECT issue_id, CASE
        WHEN COALESCE(data->'user'->>'id', '') <> '' THEN 'id:' || (data->'user'->>'id')
        WHEN COALESCE(data->'user'->>'email', '') <> '' THEN 'email:' || (data->'user'->>'email')
        WHEN COALESCE(data->'user'->>'username', '') <> '' THEN 'username:' || (data->'user'->>'username')
        WHEN COALESCE(data->'user'->>'ip_address', '') <> '' THEN 'ip:' || (data->'user'->>'ip_address')
    END AS k FROM errors.events) e
WHERE k IS NOT NULL;
UPDATE errors.issues i SET user_count = u.n FROM (SELECT issue_id, count(*) AS n FROM errors.issue_users GROUP BY issue_id) u WHERE u.issue_id = i.id;
