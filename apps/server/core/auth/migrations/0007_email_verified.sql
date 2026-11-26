-- Email verification: set when the user proved access to their address (verification link, a
-- sign-in provider asserting the address as verified, a self-service reset link, instance setup).
-- Existing users count as verified, so nothing changes for them on upgrade.
ALTER TABLE auth.users ADD COLUMN email_verified_at timestamptz;
UPDATE auth.users SET email_verified_at = created_at;

-- Verification links mailed to the account's address: SHA-256 of the token, 24 hours, one use.
CREATE TABLE auth.email_verifications (
    token_hash bytea PRIMARY KEY,
    user_id uuid NOT NULL REFERENCES auth.users (id) ON DELETE CASCADE,
    created_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL
);
CREATE INDEX email_verifications_user_idx ON auth.email_verifications (user_id);
