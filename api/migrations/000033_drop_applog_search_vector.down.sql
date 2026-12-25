-- A plain, empty column: TimescaleDB refuses to add a generated one to a
-- hypertable with columnstore. It is here so that the down file of 000031 can
-- index it. A version older than v0.2.0 starts on it, but finds nothing when
-- it searches applog.
ALTER TABLE applog_events ADD COLUMN IF NOT EXISTS search_vector tsvector;
