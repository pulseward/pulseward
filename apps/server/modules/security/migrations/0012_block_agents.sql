-- AI agent categories (agents.go) the SDKs refuse on guarded requests, in every mode; empty = none.
ALTER TABLE security.policies ADD COLUMN block_agents text[] NOT NULL DEFAULT '{}';
