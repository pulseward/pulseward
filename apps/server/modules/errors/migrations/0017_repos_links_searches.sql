-- A project's source repository (repos.go): stack frames of in-app code link to their file and
-- line there. stack_root/source_root are the code mapping: a frame path starting with stack_root
-- has it replaced by source_root.
CREATE TABLE errors.repositories (
    project_id uuid PRIMARY KEY REFERENCES tenancy.projects (id) ON DELETE CASCADE,
    url text NOT NULL,
    provider text NOT NULL CHECK (provider IN ('github', 'gitlab', 'bitbucket', 'gitea')),
    default_branch text NOT NULL DEFAULT 'main',
    stack_root text NOT NULL DEFAULT '',
    source_root text NOT NULL DEFAULT '',
    updated_at timestamptz NOT NULL DEFAULT now()
);

-- Files a release commit changed, as sentry-cli set-commits sends them (patch_set): the issue
-- page's suspect commits are the commits that touched files of the event's in-app frames.
CREATE TABLE errors.release_commit_files (
    project_id uuid NOT NULL,
    version text NOT NULL,
    position integer NOT NULL,
    path text NOT NULL,
    type text NOT NULL DEFAULT 'M', -- A added, M modified, D deleted
    PRIMARY KEY (project_id, version, position, path),
    FOREIGN KEY (project_id, version, position) REFERENCES errors.release_commits (project_id, version, position) ON DELETE CASCADE
);

-- External links of an issue (a Jira, Linear or GitHub ticket).
CREATE TABLE errors.issue_links (
    id uuid PRIMARY KEY DEFAULT uuidv7(),
    issue_id uuid NOT NULL REFERENCES errors.issues (id) ON DELETE CASCADE,
    url text NOT NULL,
    title text NOT NULL DEFAULT '',
    created_by uuid REFERENCES auth.users (id) ON DELETE SET NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX issue_links_issue_idx ON errors.issue_links (issue_id, created_at);

-- Saved issue searches, shared within the organization. query is the issue list's URL query
-- string; projects are those the search covered when saved (listed only to users who see all).
CREATE TABLE errors.saved_searches (
    id uuid PRIMARY KEY DEFAULT uuidv7(),
    org_id uuid NOT NULL REFERENCES tenancy.organizations (id) ON DELETE CASCADE,
    name text NOT NULL CHECK (length(name) BETWEEN 1 AND 100),
    query text NOT NULL DEFAULT '' CHECK (length(query) <= 4000),
    projects uuid[] NOT NULL DEFAULT '{}',
    created_by uuid REFERENCES auth.users (id) ON DELETE SET NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX saved_searches_org_idx ON errors.saved_searches (org_id, lower(name));

-- Sentry Crons check-ins (checkin.go): whether a check-in with monitor_config may create a missing
-- Uptime heartbeat monitor. Off by default (a DSN is public); a project without a row is off.
CREATE TABLE errors.cron_settings (
    project_id uuid PRIMARY KEY REFERENCES tenancy.projects (id) ON DELETE CASCADE,
    create_monitors boolean NOT NULL DEFAULT false,
    updated_at timestamptz NOT NULL DEFAULT now()
);
