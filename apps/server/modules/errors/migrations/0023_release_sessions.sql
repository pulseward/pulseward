-- Sessions the Sentry SDKs report per release and environment (sessions.go), by UTC day of arrival.
-- crashed: ended by a crash or an unhandled error. Kept for the retention period.
CREATE TABLE errors.release_sessions (
    project_id uuid NOT NULL,
    day date NOT NULL,
    release text NOT NULL,
    environment text NOT NULL,
    sessions bigint NOT NULL DEFAULT 0,
    crashed bigint NOT NULL DEFAULT 0,
    PRIMARY KEY (project_id, day, release, environment),
    FOREIGN KEY (project_id, release) REFERENCES errors.releases (project_id, version) ON DELETE CASCADE
);
CREATE INDEX release_sessions_release_idx ON errors.release_sessions (project_id, release);
