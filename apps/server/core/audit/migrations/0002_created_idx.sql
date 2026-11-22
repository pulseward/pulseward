-- Retention deletes by age; the org log scans account events (no org) of its members by time.
CREATE INDEX events_created_idx ON audit.events (created_at);
