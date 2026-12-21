-- Auto-resolve per project (autoresolve.go): unresolved issues without a new event for this many days
-- are resolved. No row = off.
CREATE TABLE errors.auto_resolve (
    project_id uuid PRIMARY KEY REFERENCES tenancy.projects (id) ON DELETE CASCADE,
    days integer NOT NULL CHECK (days BETWEEN 1 AND 365),
    updated_at timestamptz NOT NULL DEFAULT now()
);
