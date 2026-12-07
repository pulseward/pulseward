-- Per-setting actions replace the global mode: rules carry their action in rules (jsonb; policies
-- without it are read with their old mode and auto block), the lists get theirs here.
ALTER TABLE security.policies
    ADD COLUMN countries_action text NOT NULL DEFAULT 'monitor' CHECK (countries_action IN ('monitor', 'block')),
    ADD COLUMN reputation_monitor text[] NOT NULL DEFAULT '{botnet,spamhaus,tor}',
    ADD COLUMN monitor_agents text[] NOT NULL DEFAULT '{assistant,search,training}';

-- Country lists refused requests in every mode before: they keep blocking.
UPDATE security.policies SET countries_action = 'block' WHERE block_countries <> '{}' OR allow_countries <> '{}';

-- A blocked agent category is not monitored as well.
UPDATE security.policies SET monitor_agents = ARRAY(SELECT unnest(monitor_agents) EXCEPT SELECT unnest(block_agents) ORDER BY 1)
WHERE block_agents <> '{}';

-- Nor a blocked reputation category.
UPDATE security.policies SET reputation_monitor = ARRAY(SELECT unnest(reputation_monitor) EXCEPT SELECT unnest(reputation_block) ORDER BY 1)
WHERE reputation_block <> '{}';
