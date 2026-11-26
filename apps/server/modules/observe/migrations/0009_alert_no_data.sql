-- What a rule does when its aggregation has no data (a metric or span p95 that stopped reporting):
-- ok (counts as not holding: resolves), alert (state no_data, event alert.no_data) or keep (stays
-- in its state). Aggregations that can be without data default to keep (alerts.go defaultNoData).
ALTER TABLE observe.alert_rules
    ADD COLUMN no_data text NOT NULL DEFAULT 'ok' CHECK (no_data IN ('ok', 'alert', 'keep')),
    DROP CONSTRAINT alert_rules_state_check,
    ADD CONSTRAINT alert_rules_state_check CHECK (state IN ('ok', 'firing', 'no_data', 'error'));
UPDATE observe.alert_rules SET no_data = 'keep' WHERE signal = 'metrics' OR agg IN ('error_rate', 'p95');
