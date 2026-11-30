-- Alerts per group: a rule with group_by (service.name or an attribute key) evaluates every group
-- (a value of group_by) on its own (alerts.go evaluateGroups). alert_groups holds the groups that
-- are not ok (firing or no_data) with their own level, cooldown and last value; a group that turns
-- ok (also after a day without data) is deleted. The rule's own state, level and value then
-- summarize its groups; groups_over counts the groups beyond the cap at the last evaluation.
ALTER TABLE observe.alert_rules
    ADD COLUMN group_by text NOT NULL DEFAULT '',
    ADD COLUMN groups_over int NOT NULL DEFAULT 0;

CREATE TABLE observe.alert_groups (
    rule_id uuid NOT NULL REFERENCES observe.alert_rules (id) ON DELETE CASCADE,
    grp text NOT NULL, -- the group's value, '' when the attribute is missing
    state text NOT NULL CHECK (state IN ('firing', 'no_data')),
    level text NOT NULL DEFAULT '' CHECK (level IN ('', 'warning', 'critical')),
    fired_level text NOT NULL DEFAULT '' CHECK (fired_level IN ('', 'warning', 'critical')),
    last_value double precision,
    last_fired_at timestamptz,
    seen_at timestamptz NOT NULL, -- the last evaluation that had data for the group
    PRIMARY KEY (rule_id, grp)
);

-- The group of a transition ('' for rules without group_by).
ALTER TABLE observe.alert_history ADD COLUMN grp text NOT NULL DEFAULT '';
