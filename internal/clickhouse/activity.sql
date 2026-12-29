-- One row for each ID and week in which it did something, so that counting people does not
-- read every event. ClickHouse joins rows with the same key later, so queries must too.
-- Adding the same events twice changes nothing.
CREATE TABLE IF NOT EXISTS activity (
    project_id  UInt64,
    week        Date32, -- its Monday
    distinct_id String,
    days        SimpleAggregateFunction(groupBitOr, UInt8), -- Monday is the lowest bit
    names       SimpleAggregateFunction(groupUniqArrayArray, Array(String)) -- of its events
) ENGINE = AggregatingMergeTree
ORDER BY (project_id, week, distinct_id)
SETTINGS
    fsync_after_insert = 1, fsync_part_directory = 1,
    -- A repeated batch must always get here, in case only its events were stored before.
    non_replicated_deduplication_window = 0, replicated_deduplication_window = 0
