-- Notification channels: org-wide defaults (used by projects without their own rule) and a mode
-- per monitor: default (the defaults), add (defaults + channel_ids), only (channel_ids), none (muted).
ALTER TABLE uptime.monitors ADD COLUMN notify_mode text NOT NULL DEFAULT 'default' CHECK (notify_mode IN ('default', 'add', 'only', 'none'));
UPDATE uptime.monitors SET notify_mode = 'only' WHERE channel_ids IS NOT NULL;

CREATE TABLE uptime.org_alert_rules (
    org_id uuid PRIMARY KEY REFERENCES tenancy.organizations (id) ON DELETE CASCADE,
    channel_ids text[] NOT NULL DEFAULT '{}',
    on_degraded boolean NOT NULL DEFAULT true,
    on_recovery boolean NOT NULL DEFAULT true,
    remind_minutes integer NOT NULL DEFAULT 0,
    updated_at timestamptz NOT NULL DEFAULT now()
);
