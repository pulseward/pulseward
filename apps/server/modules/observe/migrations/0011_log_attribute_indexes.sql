-- GIN indexes for attribute conditions of the log search (search.go: key=value is jsonb
-- containment on attributes OR resource, so both columns need one for a bitmap OR). Declared on
-- the partitioned parent, they are built on every existing partition now (CONCURRENTLY is not
-- possible on a partitioned table; the server migrates before it serves, so this delays its start by
-- the time to index the retained logs) and created with every new partition.
-- jsonb_path_ops: smaller and faster than jsonb_ops; it serves @> only (key:* and numeric
-- comparisons scan the time range like before).
CREATE INDEX logs_attributes_idx ON observe.logs USING gin (attributes jsonb_path_ops);
CREATE INDEX logs_resource_idx ON observe.logs USING gin (resource jsonb_path_ops);
