-- Requests the SDK refused because of a block action: it reports them as access.blocked with the
-- action's ID in attributes.action (aggregated per minute), and the actions list counts them per action.
CREATE INDEX events_refused_idx ON security.events ((attributes->>'action'), timestamp) WHERE type = 'access.blocked';
