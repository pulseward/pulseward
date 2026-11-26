-- Email channels send one message per recipient. email_done holds a keyed hash (HMAC under the
-- channel key, never the address) of each recipient that accepted this delivery, so a retry only
-- goes to the recipients that failed temporarily.
ALTER TABLE notify.deliveries ADD COLUMN email_done text[] NOT NULL DEFAULT '{}';
