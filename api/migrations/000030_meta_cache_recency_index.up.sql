-- The default meta lists hold the most recently seen values. The primary key
-- (column_name, value) cannot serve that order, so without these indexes every
-- request sorts all cached values of the column. NULLS LAST matches the
-- ORDER BY in the store; an index without it cannot serve the query.
--
-- The caches are plain tables with one row per distinct value, so each build
-- blocks their triggers only briefly.
CREATE INDEX IF NOT EXISTS idx_srvlog_meta_cache_recency
    ON srvlog_meta_cache (column_name, last_seen_at DESC NULLS LAST, value);
CREATE INDEX IF NOT EXISTS idx_netlog_meta_cache_recency
    ON netlog_meta_cache (column_name, last_seen_at DESC NULLS LAST, value);
CREATE INDEX IF NOT EXISTS idx_applog_meta_cache_recency
    ON applog_meta_cache (column_name, last_seen_at DESC NULLS LAST, value);
