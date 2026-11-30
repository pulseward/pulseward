-- Per-minute RED rollups of spans (rollups.go), written at ingest in the same transaction as the
-- spans: per project, minute, service, environment, span name and kind, the span count, error
-- count and a sparse log-bucket histogram of durations (buckets[k] is the bucket index, counts[k]
-- its spans). Server and consumer spans (kinds 2, 5) keep their name and kind; all other spans of
-- a service share one row with kind 0 and name '' (counts only). Every ingest request adds its own
-- rows; compactRollups merges the rows of a key later. Day-partitioned like spans (partitions.go).
CREATE TABLE observe.span_rollups (
    project_id uuid NOT NULL,
    minute timestamptz NOT NULL,
    service text NOT NULL,
    environment text NOT NULL DEFAULT '',
    name text NOT NULL,
    kind smallint NOT NULL,
    count bigint NOT NULL,
    errors bigint NOT NULL,
    buckets smallint[] NOT NULL DEFAULT '{}',
    counts bigint[] NOT NULL DEFAULT '{}'
) PARTITION BY RANGE (minute);
CREATE INDEX span_rollups_idx ON observe.span_rollups (project_id, minute, service);

-- Spans stored before this time have no rollups: ranges starting earlier read the raw spans. Ten
-- minutes ahead, so instances of the previous release still running during an upgrade (they store
-- spans without rollups) are covered.
CREATE TABLE observe.rollup_state (
    since timestamptz NOT NULL
);
INSERT INTO observe.rollup_state VALUES (now() + interval '10 minutes');
