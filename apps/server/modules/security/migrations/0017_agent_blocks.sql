-- Agents may block the subject of a finding for a limited time (contain.go): the project's opt-in, and
-- the API token that created an action through it (no foreign key: the action outlives the token).
ALTER TABLE security.policies ADD COLUMN agent_blocks boolean NOT NULL DEFAULT false;
ALTER TABLE security.actions ADD COLUMN token_id uuid;
