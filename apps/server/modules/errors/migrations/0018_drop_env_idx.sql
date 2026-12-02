-- No query filters issue_environments by environment alone (every read goes through the primary
-- key), and an index holding last_seen made the per-event upsert a non-HOT update.
DROP INDEX errors.issue_environments_env_idx;
