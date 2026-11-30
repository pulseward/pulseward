CREATE SCHEMA notifications;

-- One personal notification in one user's inbox. org_id NULL = an account notification. Items are
-- re-checked against the reader's permissions when listed (source's overview.view in project_id).
CREATE TABLE notifications.items (
    id uuid PRIMARY KEY DEFAULT uuidv7(),
    user_id uuid NOT NULL REFERENCES auth.users ON DELETE CASCADE,
    org_id uuid REFERENCES tenancy.organizations ON DELETE CASCADE,
    project_id uuid REFERENCES tenancy.projects ON DELETE CASCADE,
    source text NOT NULL,
    event text NOT NULL,
    category text NOT NULL,
    severity text NOT NULL,
    title text NOT NULL,
    body text NOT NULL DEFAULT '',
    path text NOT NULL DEFAULT '',
    dedup_key text NOT NULL DEFAULT '',
    count int NOT NULL DEFAULT 1,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    read_at timestamptz
);
CREATE INDEX items_user_idx ON notifications.items (user_id, updated_at DESC, id DESC);
CREATE INDEX items_unread_idx ON notifications.items (user_id) WHERE read_at IS NULL;
CREATE UNIQUE INDEX items_dedup_idx ON notifications.items (user_id, dedup_key) WHERE read_at IS NULL AND dedup_key <> '';
CREATE INDEX items_created_idx ON notifications.items (created_at);

-- A missing row is the category's default (inbox).
CREATE TABLE notifications.preferences (
    user_id uuid NOT NULL REFERENCES auth.users ON DELETE CASCADE,
    category text NOT NULL,
    mode text NOT NULL CHECK (mode IN ('inbox', 'off')),
    PRIMARY KEY (user_id, category)
);
