-- Alert rules choose the finding events they notify of: finding.opened, finding.escalated
-- (severity raised in place), finding.resolved. Existing rules get the default (opened, escalated).
ALTER TABLE security.alert_rules ADD COLUMN events text[] NOT NULL DEFAULT '{finding.opened,finding.escalated}';

-- Org opt-in for automatic blocks across projects: without it, a finding spanning several
-- projects auto blocks only in the project that raised it (set with org-wide security.settings.manage).
ALTER TABLE security.org_policies ADD COLUMN auto_block_org_wide boolean NOT NULL DEFAULT false;
