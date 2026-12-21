-- The 24 h counts of the monitor list and /metrics read one day of statuses per monitor: with the
-- status in the index they need no table access. It has the same keys as check_results_monitor_idx,
-- which it replaces. Built on every partition now, so the first start takes the time to index the
-- retained results (CONCURRENTLY is not possible on a partitioned table).
CREATE INDEX check_results_status_idx ON uptime.check_results (monitor_id, checked_at DESC) INCLUDE (status);
DROP INDEX uptime.check_results_monitor_idx;
