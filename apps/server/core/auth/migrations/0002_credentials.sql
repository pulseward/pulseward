-- argon2id PHC string; NULL for users who only sign in with OAuth/OIDC.
ALTER TABLE auth.users ADD COLUMN password_hash text;

CREATE TABLE auth.sessions (
    id uuid PRIMARY KEY DEFAULT uuidv7(),
    user_id uuid NOT NULL REFERENCES auth.users (id) ON DELETE CASCADE,
    token_hash bytea NOT NULL UNIQUE, -- SHA-256 of the cookie value
    created_at timestamptz NOT NULL DEFAULT now(),
    last_seen_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL, -- absolute lifetime
    ip text NOT NULL DEFAULT '',
    user_agent text NOT NULL DEFAULT '',
    revoked_at timestamptz
);
CREATE INDEX sessions_user_idx ON auth.sessions (user_id);

CREATE TABLE auth.identities (
    id uuid PRIMARY KEY DEFAULT uuidv7(),
    user_id uuid NOT NULL REFERENCES auth.users (id) ON DELETE CASCADE,
    provider text NOT NULL,
    subject text NOT NULL,
    email text NOT NULL DEFAULT '',
    created_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (provider, subject)
);
CREATE INDEX identities_user_idx ON auth.identities (user_id);

-- One row per user; enabled_at NULL while setup is not confirmed yet.
CREATE TABLE auth.totp (
    user_id uuid PRIMARY KEY REFERENCES auth.users (id) ON DELETE CASCADE,
    secret bytea NOT NULL, -- AES-GCM under PULSEWARD_SECRET_KEY
    enabled_at timestamptz,
    last_step bigint NOT NULL DEFAULT 0, -- last accepted time step (replay protection)
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE auth.recovery_codes (
    user_id uuid NOT NULL REFERENCES auth.users (id) ON DELETE CASCADE,
    code_hash bytea NOT NULL,
    used_at timestamptz,
    PRIMARY KEY (user_id, code_hash)
);

-- First factor passed, second factor pending.
CREATE TABLE auth.pending_logins (
    token_hash bytea PRIMARY KEY,
    user_id uuid NOT NULL REFERENCES auth.users (id) ON DELETE CASCADE,
    method text NOT NULL,
    expires_at timestamptz NOT NULL
);

CREATE TABLE auth.password_resets (
    token_hash bytea PRIMARY KEY,
    user_id uuid NOT NULL REFERENCES auth.users (id) ON DELETE CASCADE,
    created_by uuid REFERENCES auth.users (id) ON DELETE SET NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL,
    used_at timestamptz
);
