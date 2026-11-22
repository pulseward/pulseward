-- A key belongs to one product module and only opens that module's ingest routes. Keys created
-- before this migration were meant for the security SDK, the only bearer-key consumer planned then.
ALTER TABLE tenancy.api_keys ADD COLUMN module text NOT NULL DEFAULT 'security';
ALTER TABLE tenancy.api_keys ALTER COLUMN module DROP DEFAULT;
