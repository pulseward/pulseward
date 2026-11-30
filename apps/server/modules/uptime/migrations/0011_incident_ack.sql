-- Acknowledging an open incident ("seen, working on it") stops its reminders (remind_minutes and a
-- monitor's resend_every) until it is resolved or unacknowledged. A new incident starts unacknowledged.
ALTER TABLE uptime.incidents ADD COLUMN acknowledged_at timestamptz,
    ADD COLUMN acknowledged_by uuid REFERENCES auth.users (id) ON DELETE SET NULL;
