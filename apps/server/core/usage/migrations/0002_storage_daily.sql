-- Size of the database per UTC day, for the instance admin's growth chart: one row per schema with
-- its tables, indexes and TOAST, and 'pg_catalog' for the rest of the database. The last
-- measurement of a day stays; instance-wide, so no organization.
CREATE TABLE usage.storage_daily (
    day date NOT NULL,
    module text NOT NULL,
    bytes bigint NOT NULL,
    PRIMARY KEY (day, module)
);
