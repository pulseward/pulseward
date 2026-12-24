-- Browsers that get push notifications (Web Push). A subscription belongs to the session that turned
-- it on: nothing is sent once that session has ended, until the same user signs in there again.
-- sealed is the AES-GCM sealed subscription (endpoint and keys) under a key derived from
-- PULSEWARD_SECRET_KEY; endpoint_hash (SHA-256) finds it again.
CREATE TABLE notifications.push_subscriptions (
    id uuid PRIMARY KEY DEFAULT uuidv7(),
    user_id uuid NOT NULL REFERENCES auth.users ON DELETE CASCADE,
    session_id uuid NOT NULL UNIQUE REFERENCES auth.sessions ON DELETE CASCADE,
    endpoint_hash bytea NOT NULL UNIQUE,
    sealed bytea NOT NULL,
    label text NOT NULL DEFAULT '', -- browser and OS, from the user agent
    hide_details boolean NOT NULL DEFAULT false,
    created_at timestamptz NOT NULL DEFAULT now(),
    last_sent_at timestamptz
);
CREATE INDEX push_subscriptions_user_idx ON notifications.push_subscriptions (user_id);
