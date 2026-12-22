CREATE INDEX IF NOT EXISTS idx_applog_search ON applog_events USING GIN (search_vector);
