-- Security SDK versions seen per project (sdk.go): the X-Pulseward-SDK header of the policy fetch
-- and event batches, written at most once a minute per project and version, read for 30 days.
CREATE TABLE security.sdk_versions (
    project_id uuid NOT NULL REFERENCES tenancy.projects ON DELETE CASCADE,
    version    text NOT NULL,
    last_seen  timestamptz NOT NULL,
    PRIMARY KEY (project_id, version)
);
