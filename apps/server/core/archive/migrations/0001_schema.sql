CREATE SCHEMA archive;

-- Where an organization archives to: an S3 bucket, or the server's archive directory (every column
-- from endpoint to secret is empty then). secret is sealed (AES-GCM).
CREATE TABLE archive.targets (
    org_id uuid PRIMARY KEY REFERENCES tenancy.organizations (id) ON DELETE CASCADE,
    storage text NOT NULL CHECK (storage IN ('s3', 'directory')),
    endpoint text NOT NULL,
    region text NOT NULL,
    bucket text NOT NULL,
    prefix text NOT NULL DEFAULT '',
    access_key text NOT NULL,
    secret text NOT NULL,
    kinds text[] NOT NULL, -- "<module>.<kind>"
    failures integer NOT NULL DEFAULT 0, -- uploads failed in a row
    failing_since timestamptz, -- NULL: the last upload worked
    updated_at timestamptz NOT NULL DEFAULT now()
);

-- One file per day and kind, of a project or (project_id NULL) of the organization.
CREATE TABLE archive.files (
    id uuid PRIMARY KEY DEFAULT uuidv7(),
    org_id uuid NOT NULL REFERENCES tenancy.organizations (id) ON DELETE CASCADE,
    project_id uuid REFERENCES tenancy.projects (id) ON DELETE CASCADE,
    kind text NOT NULL,
    day date NOT NULL,
    -- pending; done; empty: no data that day, no file; missed: given up, the data was deleted
    status text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'done', 'empty', 'missed')),
    object_key text NOT NULL DEFAULT '',
    row_count bigint NOT NULL DEFAULT 0,
    bytes bigint NOT NULL DEFAULT 0, -- compressed
    attempts integer NOT NULL DEFAULT 0,
    last_error text NOT NULL DEFAULT '',
    due_at timestamptz NOT NULL DEFAULT now(),
    next_attempt_at timestamptz NOT NULL DEFAULT now(),
    claimed_until timestamptz, -- being written; free again after it (the instance died)
    finished_at timestamptz,
    UNIQUE NULLS NOT DISTINCT (org_id, project_id, kind, day)
);
CREATE INDEX files_due_idx ON archive.files (next_attempt_at) WHERE status = 'pending';
CREATE INDEX files_project_idx ON archive.files (project_id);
