-- An alert rule can skip findings that were handled automatically (statusSQL in api.go). alert_skipped
-- marks a finding such a rule skipped, so the rule is notified once if the finding is open again.
ALTER TABLE security.alert_rules ADD COLUMN skip_auto_handled boolean NOT NULL DEFAULT false;
ALTER TABLE security.findings ADD COLUMN alert_skipped boolean NOT NULL DEFAULT false;
