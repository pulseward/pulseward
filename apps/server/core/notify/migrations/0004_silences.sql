-- Silences: for a time window, notifications of the org (or of some products and/or projects) are
-- not delivered. Notify checks them in the same statement that enqueues, so they apply on every
-- instance at once. sources empty = every product; project_ids empty = the whole org (and
-- notifications without a project). ended_at set = ended early.
CREATE TABLE notify.silences (
    id uuid PRIMARY KEY DEFAULT uuidv7(),
    org_id uuid NOT NULL REFERENCES tenancy.organizations (id) ON DELETE CASCADE,
    name text NOT NULL DEFAULT '',
    starts_at timestamptz NOT NULL,
    ends_at timestamptz NOT NULL CHECK (ends_at > starts_at),
    sources text[] NOT NULL DEFAULT '{}',
    project_ids uuid[] NOT NULL DEFAULT '{}',
    created_by uuid REFERENCES auth.users (id) ON DELETE SET NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    ended_at timestamptz,
    ended_by uuid REFERENCES auth.users (id) ON DELETE SET NULL
);
CREATE INDEX silences_org_idx ON notify.silences (org_id, ends_at DESC);

-- A silenced notification is still recorded (status silenced, never sent), naming its silence.
ALTER TABLE notify.deliveries DROP CONSTRAINT deliveries_status_check;
ALTER TABLE notify.deliveries ADD CONSTRAINT deliveries_status_check CHECK (status IN ('pending', 'sent', 'failed', 'silenced'));
ALTER TABLE notify.deliveries ADD COLUMN silence_id uuid REFERENCES notify.silences (id) ON DELETE SET NULL;
