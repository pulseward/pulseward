-- Summary metrics (count, sum and the reported quantiles) and exemplars of metric data points.
ALTER TABLE observe.metrics DROP CONSTRAINT metrics_type_check;
ALTER TABLE observe.metrics ADD CONSTRAINT metrics_type_check
    CHECK (type IN ('gauge', 'sum', 'histogram', 'exponential_histogram', 'summary'));
ALTER TABLE observe.metric_points
    ADD COLUMN quantiles jsonb, -- summaries: {"0.5": v, "0.99": v}
    ADD COLUMN exemplars jsonb; -- [{time, value, traceId, spanId, attributes}], at most 10 per point
