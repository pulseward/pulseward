-- Push channels: the sealed secret holds {"members": [user IDs]}; core/notifications sends to their
-- devices. deliveries.email_done remembers the members that got it, like email recipients.
ALTER TABLE notify.channels DROP CONSTRAINT channels_type_check;
ALTER TABLE notify.channels ADD CONSTRAINT channels_type_check
    CHECK (type IN ('slack', 'discord', 'teams', 'googlechat', 'webhook', 'alphorn', 'email', 'pagerduty', 'ntfy', 'telegram', 'push'));
