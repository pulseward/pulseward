-- The session passed two-factor authentication: at sign-in, or it enabled 2FA itself (which
-- revokes the user's other sessions). Org 2FA requirements and new API tokens read this, not
-- whether the user has 2FA. Sessions created after 2FA was enabled must have passed it.
ALTER TABLE auth.sessions ADD COLUMN two_factor boolean NOT NULL DEFAULT false;
UPDATE auth.sessions s SET two_factor = true FROM auth.totp t
WHERE t.user_id = s.user_id AND t.enabled_at IS NOT NULL AND s.created_at >= t.enabled_at;

-- Last confirmation with a password or 2FA code (POST /account/reauth). Sensitive account changes
-- need it, or the sign-in itself, within the last minutes.
ALTER TABLE auth.sessions ADD COLUMN reauth_at timestamptz;

-- Wrong second-factor codes in a row (persistent, unlike the in-memory rate limits): after too many
-- within an hour, codes are refused until the hour has passed.
ALTER TABLE auth.totp ADD COLUMN failures integer NOT NULL DEFAULT 0;
ALTER TABLE auth.totp ADD COLUMN failed_at timestamptz;
