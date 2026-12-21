-- Whether a point's value is a running total. The catalog (observe.metrics.temporality) knows only
-- the last sender's, but apps may send one metric with different temporalities. NULL: a gauge, or
-- stored before this migration (read with the catalog's temporality).
ALTER TABLE observe.metric_points ADD COLUMN cumulative boolean;
