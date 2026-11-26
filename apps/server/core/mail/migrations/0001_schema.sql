CREATE SCHEMA mail;

-- Outbox of kernel.Mailer.Send: one row per message, sent by the worker (SKIP LOCKED). payload is
-- the AES-GCM sealed message (recipients, subject, bodies: reset and invitation links) under a key
-- derived from PULSEWARD_SECRET_KEY; it is wiped once the message is sent or failed. The metadata
-- is kept 7 days.
CREATE TABLE mail.outbox (
    id uuid PRIMARY KEY DEFAULT uuidv7(),
    tag text NOT NULL,
    recipients integer NOT NULL,
    payload bytea,
    status text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending', 'sent', 'failed')),
    attempts integer NOT NULL DEFAULT 0,
    next_attempt_at timestamptz NOT NULL DEFAULT now(),
    last_error text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT now(),
    sent_at timestamptz
);
CREATE INDEX outbox_due_idx ON mail.outbox (next_attempt_at) WHERE status = 'pending';
CREATE INDEX outbox_created_idx ON mail.outbox (created_at);
