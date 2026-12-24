-- Coding agent channels: an alert starts a run of a Claude Code scheduled task, a Grok Build
-- automation or a GitHub Actions workflow.
ALTER TABLE notify.channels DROP CONSTRAINT channels_type_check;
ALTER TABLE notify.channels ADD CONSTRAINT channels_type_check
    CHECK (type IN ('slack', 'discord', 'teams', 'googlechat', 'webhook', 'alphorn', 'email', 'pagerduty', 'ntfy', 'telegram', 'push',
        'claude', 'grok', 'github'));
