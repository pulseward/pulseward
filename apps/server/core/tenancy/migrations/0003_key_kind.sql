-- Ingest keys may become public (a Sentry DSN in a browser bundle) and only send data; upload keys
-- are secret and may write artifacts (source maps). Existing keys are ingest keys.
ALTER TABLE tenancy.api_keys ADD COLUMN kind text NOT NULL DEFAULT 'ingest' CHECK (kind IN ('ingest', 'upload'));
