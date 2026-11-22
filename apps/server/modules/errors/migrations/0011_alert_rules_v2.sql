-- Alert rules v2: org-wide rules with an optional project filter, several triggers, combinable
-- filters, delivery through the org's notification channels (core/notify, kernel.Notifier).
--
-- Legacy columns: project_id (the rule's old project) and targets (the embedded, sealed webhooks)
-- stay until the startup step in alert_run.go (migrateLegacyAlerts) has turned each target into an
-- org notification channel, linked it in channel_ids, set org_id and emptied targets. Rules with
-- org_id NULL are not evaluated until then. A later migration may drop both columns.
ALTER TABLE errors.alert_rules
    ADD COLUMN org_id uuid REFERENCES tenancy.organizations (id) ON DELETE CASCADE,
    ADD COLUMN project_ids uuid[] NOT NULL DEFAULT '{}', -- empty = every project of the org
    -- [{type, count?, minutes?, factor?, hours?}], see alert.go
    ADD COLUMN triggers jsonb NOT NULL DEFAULT '[]',
    -- {environment, minLevel, release, tags: [{key, value}], contains, issueType, assigned}
    ADD COLUMN filters jsonb NOT NULL DEFAULT '{}',
    ADD COLUMN channel_ids uuid[] NOT NULL DEFAULT '{}', -- notify.channels, validated via kernel.Notifier
    ADD COLUMN assign_to uuid REFERENCES auth.users (id) ON DELETE SET NULL,
    ADD COLUMN rule_cooldown_minutes integer NOT NULL DEFAULT 0, -- the rule notifies at most once per N minutes (0 = no limit)
    ADD COLUMN muted_until timestamptz,
    ADD COLUMN last_fired_at timestamptz,
    ALTER COLUMN project_id DROP NOT NULL,
    ALTER COLUMN targets SET DEFAULT '[]';
COMMENT ON COLUMN errors.alert_rules.cooldown_minutes IS 'per issue: notify at most once per issue per N minutes';

UPDATE errors.alert_rules SET
    project_ids = ARRAY[project_id],
    triggers = (SELECT coalesce(jsonb_agg(t), '[]') FROM (
        SELECT jsonb_build_object('type', 'new_issue') AS t WHERE on_new
        UNION ALL SELECT jsonb_build_object('type', 'regression') WHERE on_regression
        UNION ALL SELECT jsonb_build_object('type', 'frequency', 'count', freq_count, 'minutes', freq_minutes) WHERE freq_count IS NOT NULL) x),
    filters = jsonb_build_object('environment', environment, 'minLevel', min_level);

ALTER TABLE errors.alert_rules
    DROP COLUMN on_new, DROP COLUMN on_regression, DROP COLUMN freq_count, DROP COLUMN freq_minutes,
    DROP COLUMN environment, DROP COLUMN min_level;
DROP INDEX errors.alert_rules_project_idx;
CREATE INDEX alert_rules_org_idx ON errors.alert_rules (org_id);
CREATE INDEX alert_rules_legacy_idx ON errors.alert_rules (id) WHERE org_id IS NULL OR targets <> '[]';

-- Deliveries moved to notify.deliveries (with the delivery log). Pending rows of the old outbox
-- are dropped with it: they were retries of the last minutes before the upgrade.
DROP TABLE errors.alert_deliveries;
