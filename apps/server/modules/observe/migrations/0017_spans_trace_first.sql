-- Filtering root spans by a span anywhere in their trace (service, name, attribute) over many projects
-- probes one trace in every project of the request: with the trace first that is one index descent, not
-- one per project. spans_time_idx takes over what the old index did by its project prefix (is there any
-- data, counts, deletes of one project). Built on every partition now, so the first start takes the time
-- to index the retained spans and ingestion waits for it (CONCURRENTLY is not possible on a partitioned
-- table).
CREATE INDEX spans_trace_id_idx ON observe.spans (trace_id, project_id);
CREATE INDEX spans_time_idx ON observe.spans (project_id, start_time);
DROP INDEX observe.spans_trace_idx;
