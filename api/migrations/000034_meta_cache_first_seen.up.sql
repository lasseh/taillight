-- When a name was first logged, so the default lists can show the names known
-- longest beside the ones seen most recently: a burst of new names is always
-- the most recent. Names cached before this migration count as first seen now.
--
-- The triggers leave the column to its default. The caches are plain tables
-- with one row per distinct value, so each statement blocks them only briefly.
ALTER TABLE srvlog_meta_cache ADD COLUMN first_seen_at TIMESTAMPTZ NOT NULL DEFAULT now();
ALTER TABLE netlog_meta_cache ADD COLUMN first_seen_at TIMESTAMPTZ NOT NULL DEFAULT now();
ALTER TABLE applog_meta_cache ADD COLUMN first_seen_at TIMESTAMPTZ NOT NULL DEFAULT now();
CREATE INDEX idx_srvlog_meta_cache_first_seen
    ON srvlog_meta_cache (column_name, first_seen_at, value);
CREATE INDEX idx_netlog_meta_cache_first_seen
    ON netlog_meta_cache (column_name, first_seen_at, value);
CREATE INDEX idx_applog_meta_cache_first_seen
    ON applog_meta_cache (column_name, first_seen_at, value);
