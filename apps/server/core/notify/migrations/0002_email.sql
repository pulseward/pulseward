-- Email channels: the sealed secret holds {"recipients": [...]} (personal data) instead of a URL;
-- host stays empty.
ALTER TABLE notify.channels DROP CONSTRAINT channels_type_check;
ALTER TABLE notify.channels ADD CONSTRAINT channels_type_check
    CHECK (type IN ('slack', 'discord', 'teams', 'googlechat', 'webhook', 'alphorn', 'email'));
