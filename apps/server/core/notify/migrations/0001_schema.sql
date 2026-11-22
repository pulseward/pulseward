CREATE SCHEMA notify;

-- Org notification channels. secret is the AES-GCM sealed JSON {"url", "secret"} (base64) under a
-- key derived from PULSEWARD_SECRET_KEY: webhook URLs often embed a token. host is what the
-- dashboard shows instead; has_secret tells whether a signing secret / API key is set.
CREATE TABLE notify.channels (
    id uuid PRIMARY KEY DEFAULT uuidv7(),
    org_id uuid NOT NULL REFERENCES tenancy.organizations (id) ON DELETE CASCADE,
    name text NOT NULL,
    type text NOT NULL CHECK (type IN ('slack', 'discord', 'teams', 'googlechat', 'webhook', 'alphorn')),
    host text NOT NULL,
    has_secret boolean NOT NULL DEFAULT false,
    secret text NOT NULL,
    enabled boolean NOT NULL DEFAULT true,
    created_by uuid REFERENCES auth.users (id) ON DELETE SET NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX channels_org_idx ON notify.channels (org_id, name);

-- Outbox: one row per channel and notification, sent by the worker (SKIP LOCKED), kept 7 days.
-- payload is the channel-independent message; it is formatted per channel type when sent.
CREATE TABLE notify.deliveries (
    id uuid PRIMARY KEY DEFAULT uuidv7(),
    org_id uuid NOT NULL REFERENCES tenancy.organizations (id) ON DELETE CASCADE,
    channel_id uuid NOT NULL REFERENCES notify.channels (id) ON DELETE CASCADE,
    source text NOT NULL,
    event text NOT NULL,
    severity text NOT NULL,
    title text NOT NULL,
    url text NOT NULL DEFAULT '',
    payload jsonb NOT NULL,
    status text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'sent', 'failed')),
    attempts integer NOT NULL DEFAULT 0,
    next_attempt_at timestamptz NOT NULL DEFAULT now(),
    last_error text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT now(),
    sent_at timestamptz
);
CREATE INDEX deliveries_due_idx ON notify.deliveries (next_attempt_at) WHERE status = 'pending';
CREATE INDEX deliveries_org_idx ON notify.deliveries (org_id, created_at DESC);
CREATE INDEX deliveries_channel_idx ON notify.deliveries (channel_id, created_at DESC);
CREATE INDEX deliveries_created_idx ON notify.deliveries (created_at); -- history cleanup
