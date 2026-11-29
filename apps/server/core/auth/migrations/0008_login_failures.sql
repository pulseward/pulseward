-- Failed password sign-ins per (account, source) and per account, shared by every instance, so
-- running several replicas does not multiply the attempts an attacker gets. key = HMAC of the
-- bucket (email and IP never stored); the window starts at its first failure.
CREATE TABLE auth.login_failures (
    key bytea PRIMARY KEY,
    failures integer NOT NULL,
    window_start timestamptz NOT NULL
);
CREATE INDEX login_failures_window_idx ON auth.login_failures (window_start);
