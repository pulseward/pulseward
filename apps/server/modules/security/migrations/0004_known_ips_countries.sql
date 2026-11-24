-- Automatic blocks of an account that others can trigger (failed sign-ins, takeover signals): the
-- policy marks them exceptKnownIps, so the SDKs let through IPs the account signed in from before.
-- A stranger then cannot lock a user out by failing sign-ins on purpose.
ALTER TABLE security.actions ADD COLUMN except_known_ips boolean NOT NULL DEFAULT false;

-- Countries (ISO 3166-1 alpha-2, T1 = Tor) whose requests the SDKs refuse on guarded routes.
ALTER TABLE security.policies ADD COLUMN block_countries text[] NOT NULL DEFAULT '{}';
