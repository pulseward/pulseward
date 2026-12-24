-- When each aggregate trigger (volume, spike) of a rule last fired: {"volume": "<timestamptz>"}.
-- Their window is waited per trigger; last_fired_at (any trigger) only drives the rule cooldown.
-- Filled from last_fired_at, so no alert repeats after the upgrade.
ALTER TABLE errors.alert_rules ADD COLUMN trigger_fired jsonb NOT NULL DEFAULT '{}';
UPDATE errors.alert_rules SET trigger_fired = jsonb_build_object('volume', last_fired_at, 'spike', last_fired_at)
    WHERE last_fired_at IS NOT NULL;
