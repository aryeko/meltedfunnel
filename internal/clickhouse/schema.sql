-- Its name differs from the table before it, events, whose properties were one JSON text.
CREATE TABLE IF NOT EXISTS events_v2 (
    project_id  UInt64,
    event       LowCardinality(String),
    timestamp   DateTime64(6, 'UTC'),
    received_at DateTime64(6, 'UTC'),
    uuid        UUID,
    distinct_id String,
    properties  Map(LowCardinality(String), String) -- names, and values as the JSON text that Postgres writes
) ENGINE = MergeTree
-- Wrong clocks land in the first or last month, so they cannot create many partitions.
PARTITION BY clamp(toYYYYMM(timestamp), 202001, 203512)
-- toDate32, because toDate only reaches from 1970 to 2149.
ORDER BY (project_id, event, toDate32(timestamp), distinct_id, timestamp)
SETTINGS
    -- Spread the properties of an event over files by their names, one for about each name
    -- that events have, so that a query for one property does not read all others.
    map_serialization_version = 'with_buckets', map_buckets_min_avg_size = 0, map_buckets_strategy = 'linear',
    -- Recognize a repeated batch by its token. Off by default for this engine.
    non_replicated_deduplication_window = 1000,
    -- Have a batch on disk before it counts as stored. Off by default.
    fsync_after_insert = 1, fsync_part_directory = 1
