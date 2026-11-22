-- The projects a saved view covered when it was saved: it is listed only to users who may see
-- every one of them (a view names services and filters of those projects).
ALTER TABLE observe.saved_views ADD COLUMN projects uuid[] NOT NULL DEFAULT '{}';
CREATE INDEX saved_views_projects_idx ON observe.saved_views USING gin (projects);
