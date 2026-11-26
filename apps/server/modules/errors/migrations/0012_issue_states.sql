-- Resolve and ignore variants (issue_actions.go, ingest_store.go).
-- resolution '' = any new event reopens a resolved issue (regression); 'next_release' and 'release'
-- = only events of a release first seen after resolved_after reopen it (resolution_release names
-- the release for display). Ignore conditions: none set = ignored forever; the first that holds
-- returns the issue to unresolved.
ALTER TABLE errors.issues
    ADD COLUMN resolution text NOT NULL DEFAULT '' CHECK (resolution IN ('', 'next_release', 'release')),
    ADD COLUMN resolution_release text NOT NULL DEFAULT '',
    ADD COLUMN resolved_after timestamptz,
    ADD COLUMN ignore_until timestamptz,
    ADD COLUMN ignore_events bigint, -- returns once event_count reaches it
    ADD COLUMN ignore_users bigint, -- returns once user_count reaches it
    ADD COLUMN ignore_rate integer; -- until escalating: returns with more events than this in one hour
CREATE INDEX issues_ignore_until_idx ON errors.issues (ignore_until) WHERE status = 'ignored' AND ignore_until IS NOT NULL;

-- Status history of an issue. user_id NULL on resolved/ignored/unresolved = a deleted user;
-- regression and unignored are automatic (an event or a met ignore condition).
CREATE TABLE errors.issue_activity (
    id uuid PRIMARY KEY DEFAULT uuidv7(),
    issue_id uuid NOT NULL REFERENCES errors.issues (id) ON DELETE CASCADE,
    user_id uuid REFERENCES auth.users (id) ON DELETE SET NULL,
    kind text NOT NULL,
    data jsonb NOT NULL DEFAULT '{}',
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX issue_activity_issue_idx ON errors.issue_activity (issue_id, created_at DESC);
