-- Alert levels: threshold is the warning level (rules before this migration fired as warnings, so
-- they keep their meaning), critical an optional second level beyond it; at least one is set.
-- level is the level the current value holds (firing only), fired_level the highest level notified
-- since the rule started firing (a warning -> critical escalation notifies once, not on every flap).
ALTER TABLE observe.alert_rules
    ALTER COLUMN threshold DROP NOT NULL,
    ADD COLUMN critical double precision,
    ADD COLUMN level text NOT NULL DEFAULT '' CHECK (level IN ('', 'warning', 'critical')),
    ADD COLUMN fired_level text NOT NULL DEFAULT '' CHECK (fired_level IN ('', 'warning', 'critical')),
    ADD CONSTRAINT alert_rules_threshold_check CHECK (threshold IS NOT NULL OR critical IS NOT NULL);
UPDATE observe.alert_rules SET level = 'warning', fired_level = 'warning' WHERE state = 'firing';

-- Every state transition of a rule (alerts.go recordTransitions), kept 90 days and at most 500 per
-- rule (pruneAlertHistory).
CREATE TABLE observe.alert_history (
    id uuid PRIMARY KEY DEFAULT uuidv7(),
    rule_id uuid NOT NULL REFERENCES observe.alert_rules (id) ON DELETE CASCADE,
    project_id uuid NOT NULL REFERENCES tenancy.projects (id) ON DELETE CASCADE,
    at timestamptz NOT NULL,
    kind text NOT NULL CHECK (kind IN ('firing', 'escalated', 'deescalated', 'no_data', 'resolved')),
    level text NOT NULL DEFAULT '',
    value double precision,
    threshold double precision -- of the level (firing, escalated, deescalated)
);
CREATE INDEX alert_history_rule_idx ON observe.alert_history (rule_id, at DESC, id DESC);
CREATE INDEX alert_history_at_idx ON observe.alert_history (at);
