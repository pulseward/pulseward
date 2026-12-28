-- WebAuthn credentials. An account with at least one has two-factor authentication on.
CREATE TABLE auth.passkeys (
    id uuid PRIMARY KEY DEFAULT uuidv7(),
    user_id uuid NOT NULL REFERENCES auth.users (id) ON DELETE CASCADE,
    credential_id bytea NOT NULL UNIQUE,
    credential jsonb NOT NULL, -- the WebAuthn library's record: public key, flags, counter; no secret
    name text NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    last_used_at timestamptz
);
CREATE INDEX passkeys_user_idx ON auth.passkeys (user_id);

-- Started ceremonies; the row is deleted when the browser answers, so each challenge works once.
CREATE TABLE auth.passkey_challenges (
    token_hash bytea PRIMARY KEY, -- SHA-256 of the cookie value
    purpose text NOT NULL,
    session_id uuid REFERENCES auth.sessions (id) ON DELETE CASCADE, -- NULL before sign-in
    data jsonb NOT NULL,
    expires_at timestamptz NOT NULL
);
CREATE INDEX passkey_challenges_expires_idx ON auth.passkey_challenges (expires_at);

-- An account without an authenticator app gets a row too once it enters a wrong recovery code:
-- secret and enabled_at are NULL, the row only counts failures.
ALTER TABLE auth.totp ALTER COLUMN secret DROP NOT NULL;
