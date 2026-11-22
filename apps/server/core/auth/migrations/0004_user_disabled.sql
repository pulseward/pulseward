-- Set by an instance admin: the user cannot sign in, and their sessions were revoked.
ALTER TABLE auth.users ADD COLUMN disabled_at timestamptz;
