-- Confirmation mails per subscriber row within a 24-hour window: an unconfirmed address gets at
-- most a few confirmation mails a day across all pages (subscribers.go), whatever the source IP.
ALTER TABLE uptime.status_subscribers
    ADD COLUMN confirm_sent int NOT NULL DEFAULT 0,
    ADD COLUMN confirm_window timestamptz; -- start of the current window
CREATE INDEX status_subscribers_unconfirmed_email_idx ON uptime.status_subscribers (email) WHERE confirmed_at IS NULL;

