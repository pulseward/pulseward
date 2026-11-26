-- Releases created through the Sentry release API (upload.go: sentry-cli releases new/finalize/
-- set-commits/deploys). first_seen is the creation time for releases created before their first event.
ALTER TABLE errors.releases
    ADD COLUMN date_released timestamptz,
    ADD COLUMN url text NOT NULL DEFAULT '',
    ADD COLUMN ref text NOT NULL DEFAULT '';

-- Commits as sent by set-commits (replaced on each call). No author emails are stored.
CREATE TABLE errors.release_commits (
    project_id uuid NOT NULL,
    version text NOT NULL,
    position integer NOT NULL, -- order as sent
    commit_id text NOT NULL,
    repository text NOT NULL DEFAULT '',
    message text NOT NULL DEFAULT '',
    author_name text NOT NULL DEFAULT '',
    timestamp timestamptz,
    PRIMARY KEY (project_id, version, position),
    FOREIGN KEY (project_id, version) REFERENCES errors.releases (project_id, version) ON DELETE CASCADE
);

CREATE TABLE errors.release_deploys (
    id uuid PRIMARY KEY DEFAULT uuidv7(),
    project_id uuid NOT NULL,
    version text NOT NULL,
    environment text NOT NULL,
    name text NOT NULL DEFAULT '',
    url text NOT NULL DEFAULT '',
    date_started timestamptz,
    date_finished timestamptz NOT NULL,
    FOREIGN KEY (project_id, version) REFERENCES errors.releases (project_id, version) ON DELETE CASCADE
);
CREATE INDEX release_deploys_release_idx ON errors.release_deploys (project_id, version, date_finished DESC);
