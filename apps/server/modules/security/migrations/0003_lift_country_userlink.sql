-- clear: lifts the SDKs' local rule blocks and counters of a subject (sent in the policy's clear
-- list for a day, applied once per SDK instance). Revoked ip/account blocks are sent there too.
ALTER TABLE security.actions DROP CONSTRAINT actions_type_check,
    ADD CONSTRAINT actions_type_check CHECK (type IN ('block', 'allow', 'step_up', 'lock_suggested', 'clear'));

-- Link to the app's own page of a user, e.g. https://app.example.com/users/{userId}: the dashboard
-- links user IDs there instead of the app sending names to Pulseward.
ALTER TABLE security.policies ADD COLUMN user_link text NOT NULL DEFAULT '';
