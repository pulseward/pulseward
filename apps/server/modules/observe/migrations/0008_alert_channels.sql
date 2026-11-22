-- Alerts notify the organization's notification channels (core/notify, kernel.Notifier) instead
-- of their own webhooks. Rules with webhook targets cannot be mapped to channels: they are dropped
-- (no production data yet).
DELETE FROM observe.alert_rules;
DROP TABLE observe.alert_deliveries;
ALTER TABLE observe.alert_rules
    DROP COLUMN targets,
    ADD COLUMN org_id uuid NOT NULL REFERENCES tenancy.organizations (id) ON DELETE CASCADE,
    ADD COLUMN channel_ids text[] NOT NULL DEFAULT '{}';
