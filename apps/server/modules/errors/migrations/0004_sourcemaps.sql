-- Source maps uploaded with sentry-cli or the Sentry bundler plugins as artifact bundles (a zip with
-- manifest.json). Chunks arrive first (deduplicated by SHA-1), then one assemble call turns them into
-- a bundle and deletes them. Only the source maps' contents are kept (data); other files of a
-- bundle (minified sources) keep their metadata, which the release/URL lookup needs.
CREATE TABLE errors.upload_chunks (
    project_id uuid NOT NULL REFERENCES tenancy.projects (id) ON DELETE CASCADE,
    checksum text NOT NULL, -- SHA-1 hex of data
    data bytea NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (project_id, checksum)
);
CREATE INDEX upload_chunks_created_idx ON errors.upload_chunks (created_at); -- orphan cleanup

CREATE TABLE errors.artifact_bundles (
    id uuid PRIMARY KEY DEFAULT uuidv7(),
    project_id uuid NOT NULL REFERENCES tenancy.projects (id) ON DELETE CASCADE,
    checksum text NOT NULL, -- SHA-1 hex of the uploaded bundle
    bundle_id text NOT NULL DEFAULT '', -- manifest debug_id attribute
    release text NOT NULL DEFAULT '',
    dist text NOT NULL DEFAULT '',
    size bigint NOT NULL, -- uploaded (compressed) bytes
    created_at timestamptz NOT NULL DEFAULT now(),
    last_used_at timestamptz NOT NULL DEFAULT now(), -- bumped at most daily by symbolication; retention
    UNIQUE (project_id, checksum)
);
CREATE INDEX artifact_bundles_release_idx ON errors.artifact_bundles (project_id, release, dist);
CREATE INDEX artifact_bundles_used_idx ON errors.artifact_bundles (last_used_at);

CREATE TABLE errors.artifact_files (
    id uuid PRIMARY KEY DEFAULT uuidv7(),
    bundle_id uuid NOT NULL REFERENCES errors.artifact_bundles (id) ON DELETE CASCADE,
    project_id uuid NOT NULL REFERENCES tenancy.projects (id) ON DELETE CASCADE,
    url text NOT NULL, -- e.g. ~/assets/index-3f2a9c1b.js (~ matches any scheme and host)
    type text NOT NULL, -- minified_source, source_map, source, ...
    debug_id uuid,
    sourcemap text NOT NULL DEFAULT '', -- the Sourcemap header of a minified file
    data bytea -- set for source maps only
);
CREATE INDEX artifact_files_bundle_idx ON errors.artifact_files (bundle_id);
CREATE INDEX artifact_files_debug_idx ON errors.artifact_files (project_id, debug_id) WHERE debug_id IS NOT NULL;
CREATE INDEX artifact_files_url_idx ON errors.artifact_files (project_id, url);
