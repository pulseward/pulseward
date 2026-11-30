-- PagerDuty, ntfy and Telegram channels. The sealed secret holds the URL (the vendor's API, or the
-- ntfy topic URL), the key or token as secret and Telegram's chat and topic ID.
ALTER TABLE notify.channels DROP CONSTRAINT channels_type_check;
ALTER TABLE notify.channels ADD CONSTRAINT channels_type_check
    CHECK (type IN ('slack', 'discord', 'teams', 'googlechat', 'webhook', 'alphorn', 'email', 'pagerduty', 'ntfy', 'telegram'));
