-- Metrics beyond the raw retention: before a day of metric_points is deleted, its points become one
-- row per series and 5 minutes (metric_rollups.go). A series is what the raw points repeat in every
-- row (name, service, environment, attributes), stored once; key is a hash of it, last_day the last
-- day with rollups (series without any left are deleted).
CREATE TABLE observe.metric_series (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    project_id uuid NOT NULL REFERENCES tenancy.projects (id) ON DELETE CASCADE,
    key uuid NOT NULL,
    name text NOT NULL,
    service text NOT NULL,
    environment text NOT NULL,
    attributes jsonb NOT NULL,
    last_day date NOT NULL,
    UNIQUE (project_id, key)
);
CREATE INDEX metric_series_name_idx ON observe.metric_series (project_id, name);

-- Every column adds up over rows: increase, count, sum and buckets are deltas (also of cumulative
-- series), so several rows of a series and time (one per histogram layout) are fine. No foreign key,
-- like the other partitioned tables: rows without a series are unreachable and leave with retention.
CREATE TABLE observe.metric_rollups (
    time timestamptz NOT NULL, -- start of the 5 minutes
    series_id bigint NOT NULL,
    points int NOT NULL,
    covered real, -- seconds the longest delta covers (an export interval above 5 minutes)
    value_sum double precision, -- gauges and sums: of the points' values
    value_min double precision,
    value_max double precision,
    increase double precision, -- sums
    count bigint, -- histograms and summaries
    sum double precision,
    min double precision,
    max double precision,
    p50 double precision, -- summaries: averages of the reported quantiles
    p95 double precision,
    p99 double precision,
    bounds double precision[],
    buckets bigint[]
) PARTITION BY RANGE (time);
CREATE INDEX metric_rollups_series_idx ON observe.metric_rollups (series_id, time);

-- Metrics before `until` are read from the rollups, from then on from the raw points.
CREATE TABLE observe.metric_rollup_state (
    until timestamptz NOT NULL
);
INSERT INTO observe.metric_rollup_state VALUES ('epoch');
