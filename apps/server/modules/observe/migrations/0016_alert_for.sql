-- "For N minutes": a rule (or one of its groups) fires only once its condition has held at every
-- evaluation for for_minutes (0 = at once). pending_since is when it started to hold; alert_groups
-- keeps a row for such a group too, in state 'pending' (the API lists only the other states).
ALTER TABLE observe.alert_rules
    ADD COLUMN for_minutes int NOT NULL DEFAULT 0,
    ADD COLUMN pending_since timestamptz;

ALTER TABLE observe.alert_groups
    ADD COLUMN pending_since timestamptz,
    DROP CONSTRAINT alert_groups_state_check,
    ADD CONSTRAINT alert_groups_state_check CHECK (state IN ('firing', 'no_data', 'pending'));
