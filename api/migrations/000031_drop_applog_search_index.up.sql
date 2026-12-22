-- Applog search now matches parts of words with ILIKE, like the other feeds,
-- so nothing reads this index and every insert still paid for it. The
-- search_vector column stays: dropping it would break an API rolled back to
-- the previous version.
DROP INDEX IF EXISTS idx_applog_search;
