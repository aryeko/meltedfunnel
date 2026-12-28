-- A trial: one row for each ID and week in which it did something, filled from all events.
CREATE TABLE activity (
    project_id  UInt64,
    week        Date32, -- its Monday
    distinct_id String,
    days        SimpleAggregateFunction(groupBitOr, UInt8), -- Monday is the lowest bit
    names       SimpleAggregateFunction(groupUniqArrayArray, Array(String)) -- of its events
) ENGINE = AggregatingMergeTree
ORDER BY (project_id, week, distinct_id);

INSERT INTO activity
SELECT project_id, toDate32(timestamp) - (toDayOfWeek(timestamp) - 1) AS week, distinct_id,
    groupBitOr(toUInt8(bitShiftLeft(1, toDayOfWeek(timestamp) - 1))), groupUniqArray(event)
FROM events_v2
GROUP BY project_id, week, distinct_id
SETTINGS max_bytes_before_external_group_by = 2000000000;

OPTIMIZE TABLE activity FINAL;
