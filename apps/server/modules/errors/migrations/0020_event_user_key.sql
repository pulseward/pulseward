-- The event's user (ingest's userKey: SHA-256 of id, email, username or IP, NULL without a user),
-- so the "users" alert counts a window without reading every event's data. Only events such a
-- window (at most a day) can still reach are filled in; older ones stay NULL.
ALTER TABLE errors.events ADD COLUMN user_key bytea;

UPDATE errors.events SET user_key = sha256(convert_to(k, 'UTF8')) FROM (
    SELECT id AS event, CASE
        WHEN COALESCE(data->'user'->>'id', '') <> '' THEN 'id:' || (data->'user'->>'id')
        WHEN COALESCE(data->'user'->>'email', '') <> '' THEN 'email:' || (data->'user'->>'email')
        WHEN COALESCE(data->'user'->>'username', '') <> '' THEN 'username:' || (data->'user'->>'username')
        WHEN COALESCE(data->'user'->>'ip_address', '') <> '' THEN 'ip:' || (data->'user'->>'ip_address')
    END AS k
    FROM errors.events WHERE received_at > now() - interval '25 hours'
) u WHERE id = u.event AND k IS NOT NULL;
