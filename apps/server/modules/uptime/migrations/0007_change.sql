-- Content change monitors (type change): the last fetched content and a bounded history of changes.

ALTER TABLE uptime.monitors DROP CONSTRAINT monitors_type_check;
ALTER TABLE uptime.monitors ADD CONSTRAINT monitors_type_check CHECK (type IN ('http', 'tcp', 'dns', 'tls', 'heartbeat', 'ping', 'grpc',
    'websocket', 'postgres', 'mysql', 'redis', 'smtp', 'group', 'change'));
ALTER TABLE uptime.monitors
    -- SHA-256 of the compared content; NULL until the first successful check (the baseline).
    ADD COLUMN content_hash text,
    -- The compared content as text (first 64 KiB, NULL for binary content), for the next diff.
    ADD COLUMN content text;

-- At most 100 per monitor (record deletes older ones).
CREATE TABLE uptime.content_changes (
    id uuid PRIMARY KEY DEFAULT uuidv7(),
    monitor_id uuid NOT NULL REFERENCES uptime.monitors (id) ON DELETE CASCADE,
    detected_at timestamptz NOT NULL,
    added int NOT NULL,
    removed int NOT NULL,
    -- Changed lines with "+ " / "- " / "  " prefixes (capped); empty for binary content.
    diff text NOT NULL,
    size_bytes bigint NOT NULL
);
CREATE INDEX content_changes_monitor_idx ON uptime.content_changes (monitor_id, detected_at DESC);
