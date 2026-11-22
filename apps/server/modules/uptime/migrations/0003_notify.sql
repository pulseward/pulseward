-- Alerts go through the org's notification channels (core/notify, kernel.Notifier): the module's
-- own webhook channels and outbox are replaced by one alert rule per project naming channel IDs.
DROP TABLE uptime.alert_deliveries;
DROP TABLE uptime.alert_channels;

CREATE TABLE uptime.alert_rules (
    project_id uuid PRIMARY KEY REFERENCES tenancy.projects (id) ON DELETE CASCADE,
    channel_ids text[] NOT NULL DEFAULT '{}', -- core/notify channel IDs of the org
    on_degraded boolean NOT NULL DEFAULT true, -- also alert on degraded (slow, certificate expiring)
    on_recovery boolean NOT NULL DEFAULT true,
    remind_minutes integer NOT NULL DEFAULT 0, -- 0 = no reminders while down
    updated_at timestamptz NOT NULL DEFAULT now()
);

-- Alerts sent for an incident (for the timeline and reminders).
ALTER TABLE uptime.incidents
    ADD COLUMN notified_at timestamptz,
    ADD COLUMN last_notified_at timestamptz,
    ADD COLUMN reminders integer NOT NULL DEFAULT 0,
    ADD COLUMN recovery_notified boolean NOT NULL DEFAULT false;

-- The org of a monitor, for Notifier.Notify from the scheduler (no request context there).
ALTER TABLE uptime.monitors ADD COLUMN org_id uuid REFERENCES tenancy.organizations (id) ON DELETE CASCADE;
UPDATE uptime.monitors m SET org_id = p.org_id FROM tenancy.projects p WHERE p.id = m.project_id;
ALTER TABLE uptime.monitors ALTER COLUMN org_id SET NOT NULL;
