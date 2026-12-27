-- Settings of the whole instance, one row per key (settings.go names the keys); no row = the default.
CREATE TABLE auth.settings (
    key text PRIMARY KEY,
    value jsonb NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now(),
    updated_by uuid REFERENCES auth.users (id) ON DELETE SET NULL
);
