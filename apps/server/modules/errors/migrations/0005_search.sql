-- Issue search (search.go): release:, user.*: and <tag>: terms look for matching events.
CREATE INDEX events_release_idx ON errors.events (project_id, release);
CREATE INDEX events_tags_idx ON errors.events USING gin ((data->'tags') jsonb_path_ops);
CREATE INDEX events_user_idx ON errors.events USING gin ((data->'user') jsonb_path_ops);
