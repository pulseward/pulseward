-- IP reputation (reputation.go): public lists the module downloads itself (Tor exit nodes, Spamhaus
-- DROP, abuse.ch Feodo Tracker) while at least one project turned it on. Each source's entries are
-- replaced in one transaction; reputation_sources keeps the last download's outcome.
CREATE TABLE security.reputation_sources (
    source     text PRIMARY KEY,
    category   text NOT NULL,
    fetched_at timestamptz,           -- last successful download (entries are from it)
    checked_at timestamptz NOT NULL,  -- last attempt (claimed before the download)
    entries    integer NOT NULL DEFAULT 0,
    error      text NOT NULL DEFAULT '',
    copyright  text NOT NULL DEFAULT '', -- the list's own copyright text (Spamhaus DROP metadata), kept with the data
    listed_at  timestamptz            -- the list's own timestamp (Spamhaus DROP metadata)
);

CREATE TABLE security.reputation_entries (
    source     text NOT NULL REFERENCES security.reputation_sources ON DELETE CASCADE,
    category   text NOT NULL,
    cidr       cidr NOT NULL,
    PRIMARY KEY (source, cidr)
);

-- Per project, off by default: tag events from listed IPs (and data center ASNs) and optionally
-- serve the listed ranges of some categories to the SDKs as blocks. allow_countries: the only
-- countries guarded requests may come from (never set together with block_countries).
ALTER TABLE security.policies ADD COLUMN reputation boolean NOT NULL DEFAULT false,
    ADD COLUMN reputation_block text[] NOT NULL DEFAULT '{}',
    ADD COLUMN allow_countries text[] NOT NULL DEFAULT '{}';

-- Reputation categories of the event's IP at ingest (only for projects with reputation on).
ALTER TABLE security.events ADD COLUMN reputation text[] NOT NULL DEFAULT '{}';
