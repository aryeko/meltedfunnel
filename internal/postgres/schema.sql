CREATE TABLE IF NOT EXISTS projects (
    id            bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    name          text   NOT NULL,
    token_hash    bytea  NOT NULL UNIQUE, -- sends events
    read_key_hash bytea  NOT NULL UNIQUE  -- runs queries
);

CREATE TABLE IF NOT EXISTS events (
    project_id  bigint      NOT NULL,
    timestamp   timestamptz NOT NULL,
    received_at timestamptz NOT NULL,
    uuid        uuid        NOT NULL,
    event       text        NOT NULL,
    distinct_id text        NOT NULL,
    properties  jsonb       NOT NULL
) PARTITION BY RANGE (timestamp);

-- Each week has a partition, created when its first event arrives. See partitions.go.
-- This one holds events whose time is far off, mostly because a client's clock is wrong.
CREATE TABLE IF NOT EXISTS events_default PARTITION OF events DEFAULT;

-- docs/step-1 and docs/step-3 measure what each index gains and costs.

-- Events per day.
CREATE INDEX IF NOT EXISTS events_trend ON events (project_id, event, timestamp);

-- Active users per week. Holds the rows in the order the count needs, so there is
-- nothing to sort. The date_trunc expression must match the query's.
CREATE INDEX IF NOT EXISTS events_unique_users
    ON events (project_id, date_trunc('week', timestamp, 'UTC'), distinct_id, timestamp);

-- One user's latest events. Users land all over this index, so it slows storing events
-- down unless it is small. Each partition has its own, which keeps it small.
CREATE INDEX IF NOT EXISTS events_timeline ON events (project_id, distinct_id, timestamp, uuid);

-- Makes a retry safe: an event that the project already has is skipped. Postgres checks
-- uniqueness inside one partition only, so the timestamp must be part of it. A retry
-- has to send the same timestamp again, or the event is stored twice.
CREATE UNIQUE INDEX IF NOT EXISTS events_project_uuid ON events (project_id, uuid, timestamp);

-- Totals kept next to the events, so queries do not count the same events again. Each
-- event is added in the transaction that stores it. See rollups.go.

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
