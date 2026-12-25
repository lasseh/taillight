ALTER TABLE srvlog_meta_cache DROP COLUMN IF EXISTS first_seen_at;
ALTER TABLE netlog_meta_cache DROP COLUMN IF EXISTS first_seen_at;
ALTER TABLE applog_meta_cache DROP COLUMN IF EXISTS first_seen_at;
