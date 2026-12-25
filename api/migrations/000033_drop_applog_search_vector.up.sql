-- Applog search stopped reading this column in migration 000031, and
-- PostgreSQL still parses every message and its attrs to fill it. For some long
-- messages that takes seconds of database time.
ALTER TABLE applog_events DROP COLUMN IF EXISTS search_vector;
