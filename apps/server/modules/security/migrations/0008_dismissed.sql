-- Findings can be dismissed: seen and real, but no action needed (unlike false_positive, a wrong detection).
ALTER TABLE security.findings DROP CONSTRAINT findings_status_check;
ALTER TABLE security.findings ADD CONSTRAINT findings_status_check CHECK (status IN ('open', 'acknowledged', 'resolved', 'false_positive', 'dismissed'));
