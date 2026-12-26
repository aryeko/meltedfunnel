CREATE TABLE IF NOT EXISTS projects (
    id            bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    name          text   NOT NULL,
    token_hash    bytea  NOT NULL UNIQUE, -- sends events
    read_key_hash bytea  NOT NULL UNIQUE  -- runs queries
);

-- Step 0 has no index on purpose, not even a primary key: the baseline that
-- step 1 is measured against. A retried event is therefore stored twice.
CREATE TABLE IF NOT EXISTS events (
    project_id  bigint      NOT NULL,
    timestamp   timestamptz NOT NULL,
    received_at timestamptz NOT NULL,
    uuid        uuid        NOT NULL,
    event       text        NOT NULL,
    distinct_id text        NOT NULL,
    properties  jsonb       NOT NULL
);
