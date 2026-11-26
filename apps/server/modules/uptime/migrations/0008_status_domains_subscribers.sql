-- Status pages: a custom domain (served at its root, see kernel.CustomHost), email subscriptions
-- and the status last announced to subscribers (throttles status mails).
ALTER TABLE uptime.status_pages
    ADD COLUMN domain text, -- lowercase hostname, unique across the instance
    ADD COLUMN subscriptions boolean NOT NULL DEFAULT true,
    ADD COLUMN mail_status text, -- NULL until the first status round sets the baseline
    ADD COLUMN mail_status_at timestamptz;
CREATE UNIQUE INDEX status_pages_domain_idx ON uptime.status_pages (domain) WHERE domain IS NOT NULL;

-- Email subscribers (double opt-in). Tokens in mail links are HMACs of the ID, not stored.
-- Unconfirmed rows are deleted after 7 days by housekeeping.
CREATE TABLE uptime.status_subscribers (
    id uuid PRIMARY KEY DEFAULT uuidv7(),
    page_id uuid NOT NULL REFERENCES uptime.status_pages (id) ON DELETE CASCADE,
    email text NOT NULL, -- lowercase
    confirmed_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (page_id, email)
);
