-- The server and the benchmark can start together, and IF NOT EXISTS alone does not
-- keep them from creating the same thing twice. Held until this script commits.
SELECT pg_advisory_xact_lock(hashtext('meltedfunnel schema'));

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
);

-- docs/step-1 measures what each index gains and costs.

-- Events per day.
CREATE INDEX IF NOT EXISTS events_trend ON events (project_id, event, timestamp);

-- Active users per week. Holds the rows in the order the count needs, so there is
-- nothing to sort. The date_trunc expression must match the query's.
CREATE INDEX IF NOT EXISTS events_unique_users
    ON events (project_id, date_trunc('week', timestamp, 'UTC'), distinct_id, timestamp);

-- Makes a retry safe: an event whose uuid the project already has is skipped.
CREATE UNIQUE INDEX IF NOT EXISTS events_project_uuid ON events (project_id, uuid);
