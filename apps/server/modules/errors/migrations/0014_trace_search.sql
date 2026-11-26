-- Issue search trace:<id> (search.go): events carrying that trace in contexts.trace.trace_id.
CREATE INDEX events_trace_idx ON errors.events ((data->'contexts'->'trace'->>'trace_id'))
    WHERE data->'contexts'->'trace'->>'trace_id' IS NOT NULL;
