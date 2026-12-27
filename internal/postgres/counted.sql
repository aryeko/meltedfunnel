-- What steps 1 to 3 added to make queries fast in Postgres. ClickHouse answers them now, so
-- a new database has none of this. A database from before step 4 keeps it until its events
-- are copied. See upgrade.go.

CREATE INDEX IF NOT EXISTS events_trend ON events (project_id, event, timestamp);
CREATE INDEX IF NOT EXISTS events_unique_users
    ON events (project_id, date_trunc('week', timestamp, 'UTC'), distinct_id, timestamp);
CREATE INDEX IF NOT EXISTS events_timeline ON events (project_id, distinct_id, timestamp, uuid);

-- Events per day and top countries. country is '$$_posthog_breakdown_null_$$' for events
-- without one, so every event is in exactly one row.
CREATE TABLE IF NOT EXISTS daily_counts (
    project_id bigint NOT NULL,
    event      text   NOT NULL,
    day        date   NOT NULL, -- in UTC
    country    text   NOT NULL,
    events     bigint NOT NULL,
    PRIMARY KEY (project_id, event, day, country)
);

-- Active users per week. Users are listed, not counted, because counts of different
-- users cannot be added up: the same user can be in both.
CREATE TABLE IF NOT EXISTS weekly_users (
    project_id  bigint NOT NULL,
    week        date   NOT NULL, -- its Monday, in UTC
    distinct_id text   NOT NULL,
    PRIMARY KEY (project_id, week, distinct_id)
);
