-- Deleting a channel left its id on the analysis schedules that used it, and
-- the API refuses to save a schedule with an unknown channel. Deleting now
-- removes the id; this clears the ones left behind.
UPDATE analysis_schedules
SET notify_channel_ids = ARRAY(
    SELECT id FROM unnest(notify_channel_ids) AS id
    WHERE id IN (SELECT id FROM notification_channels)
);
