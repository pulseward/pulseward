-- The screenshot the feedback widget attaches (feedback.go): sniffed image bytes, gone with the report.
ALTER TABLE errors.user_reports ADD COLUMN screenshot bytea, ADD COLUMN screenshot_type text NOT NULL DEFAULT '';
