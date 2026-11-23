-- Personal API tokens: act as their user, narrowed by scopes (permission patterns) and optionally
-- one organization. Only the SHA-256 of the token is stored.
CREATE TABLE auth.api_tokens (
    id uuid PRIMARY KEY DEFAULT uuidv7(),
    user_id uuid NOT NULL REFERENCES auth.users (id) ON DELETE CASCADE,
    name text NOT NULL,
    prefix text NOT NULL,
    token_hash bytea NOT NULL UNIQUE,
    scopes text[] NOT NULL,
    -- tenancy.organizations(id); no foreign key, auth migrates before tenancy. A deleted org leaves
    -- the token without access.
    org_id uuid,
    -- The sign-in method of the session that created the token: org sign-in policies apply to it.
    method text NOT NULL DEFAULT '',
    -- The creating session had passed 2FA: the token counts as 2FA only then (and while 2FA stays on).
    two_factor boolean NOT NULL DEFAULT false,
    expires_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now(),
    last_used_at timestamptz,
    revoked_at timestamptz
);

CREATE INDEX api_tokens_user_idx ON auth.api_tokens (user_id, created_at DESC);
