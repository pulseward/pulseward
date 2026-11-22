-- Saved searches ("views") of the Observe pages, shared within the organization. query is the
-- page's URL query string (filters and time range) as the dashboard wrote it.
CREATE TABLE observe.saved_views (
    id uuid PRIMARY KEY DEFAULT uuidv7(),
    org_id uuid NOT NULL REFERENCES tenancy.organizations (id) ON DELETE CASCADE,
    page text NOT NULL CHECK (page IN ('logs', 'traces', 'metrics', 'services', 'servicemap')),
    name text NOT NULL CHECK (length(name) BETWEEN 1 AND 100),
    query text NOT NULL DEFAULT '' CHECK (length(query) <= 4000),
    created_by uuid REFERENCES auth.users (id) ON DELETE SET NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX saved_views_org_idx ON observe.saved_views (org_id, page, name);
