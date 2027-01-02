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
    properties  jsonb       NOT NULL,
    -- The transaction that stored the event, which tells what is still to be copied to
    -- ClickHouse. It is 0 for events from before copying existed. See copy.go.
    stored_xid  xid8        NOT NULL DEFAULT pg_current_xact_id()
) PARTITION BY RANGE (timestamp);

-- Each week has a partition, created when its first event arrives. See partitions.go.
-- This one holds events whose time is far off, mostly because a client's clock is wrong.
CREATE TABLE IF NOT EXISTS events_default PARTITION OF events DEFAULT;

-- Makes a retry safe: an event that the project already has is skipped. Postgres checks
-- uniqueness inside one partition only, so the timestamp must be part of it. A retry
-- has to send the same timestamp again, or the event is stored twice.
CREATE UNIQUE INDEX IF NOT EXISTS events_project_uuid ON events (project_id, uuid, timestamp);

-- Finds the events to copy. New ones always go at its end, which keeps it cheap.
CREATE INDEX IF NOT EXISTS events_stored_xid ON events (stored_xid) WHERE stored_xid > '0';

-- How far copying to ClickHouse is.
CREATE TABLE IF NOT EXISTS copy_state (
    only_row       boolean PRIMARY KEY DEFAULT true CHECK (only_row),
    -- Part of every batch's token, so another database's batch 1 is not taken for this one's.
    copy_id        uuid    NOT NULL DEFAULT gen_random_uuid(),
    batch          bigint  NOT NULL DEFAULT 0, -- the number of the last batch
    copied         bigint  NOT NULL DEFAULT 0, -- events in all finished batches
    copied_below   xid8    NOT NULL DEFAULT '1', -- events of earlier transactions are copied
    copying_below  xid8,                       -- the end of an unfinished batch
    -- True while events from before copying existed are being copied. Queries stay on
    -- Postgres until then.
    upgrading      boolean NOT NULL DEFAULT false,
    dropped_before date    NOT NULL DEFAULT '0001-01-01' -- weeks before this get no partition
);
INSERT INTO copy_state DEFAULT VALUES ON CONFLICT DO NOTHING;

-- Partitions whose events have stored_xid 0 and are still to be copied, by ranges of pages.
CREATE TABLE IF NOT EXISTS copy_old_weeks (
    partition text   PRIMARY KEY,
    pages     bigint NOT NULL,
    next_page bigint NOT NULL DEFAULT 0,
    to_page   bigint -- the end of an unfinished batch
);

-- Which person an ID belongs to, for every ID that a login named. All other IDs are a
-- person of their own. These stay when old events are dropped. See links.go.
CREATE TABLE IF NOT EXISTS person_links (
    project_id  bigint  NOT NULL,
    distinct_id text    NOT NULL,
    person_id   text    NOT NULL, -- the person's first ID
    known       boolean NOT NULL, -- the person has logged in; set only where both IDs are equal
    version     bigint  NOT NULL, -- when it last changed, as in links_version
    PRIMARY KEY (project_id, distinct_id)
);
CREATE INDEX IF NOT EXISTS person_links_person ON person_links (project_id, person_id);
CREATE INDEX IF NOT EXISTS person_links_version ON person_links (version);

ALTER TABLE copy_state
    -- False until the logins from before links existed are applied.
    ADD COLUMN IF NOT EXISTS logins_linked boolean NOT NULL DEFAULT false,
    ADD COLUMN IF NOT EXISTS links_version bigint  NOT NULL DEFAULT 0, -- of the last change
    ADD COLUMN IF NOT EXISTS links_sent    bigint  NOT NULL DEFAULT 0, -- ClickHouse has these
    -- How many copied events an unfinished deletion removes from ClickHouse, which can still
    -- have some or all of them. See expire.go.
    ADD COLUMN IF NOT EXISTS deleting      bigint,
    ADD COLUMN IF NOT EXISTS events_from   date    NOT NULL DEFAULT '0001-01-01', -- older ones are deleted
    -- When rows that were only hidden in ClickHouse were last removed from its files.
    ADD COLUMN IF NOT EXISTS wiped_at      timestamptz NOT NULL DEFAULT now(),
    -- Makes the hashes in deleted_ids useless without this database. Two UUIDs have 244 random bits.
    ADD COLUMN IF NOT EXISTS deletion_key  bytea   NOT NULL
        DEFAULT uuid_send(gen_random_uuid()) || uuid_send(gen_random_uuid());

-- Requests to delete people. See deletions.go.
CREATE TABLE IF NOT EXISTS deletions (
    id           bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    project_id   bigint      NOT NULL REFERENCES projects,
    distinct_ids text[]      NOT NULL, -- empty once they have left all files
    ids          integer     NOT NULL, -- how many there were
    events       bigint      NOT NULL DEFAULT 0,
    requested_at timestamptz NOT NULL DEFAULT now(),
    started_at   timestamptz, -- from then on distinct_ids has all IDs of these people
    copied_below xid8,        -- their events from earlier transactions are the ones to delete
    hidden_at    timestamptz,
    wiped_at     timestamptz
);
CREATE INDEX IF NOT EXISTS deletions_project ON deletions (project_id, id);
CREATE INDEX IF NOT EXISTS deletions_waiting ON deletions (id) WHERE hidden_at IS NULL;

-- The IDs of deleted people, so that events from before the deletion can be recognized.
CREATE TABLE IF NOT EXISTS deleted_ids (
    project_id bigint      NOT NULL,
    id_hash    bytea       NOT NULL,
    deleted_at timestamptz NOT NULL,
    PRIMARY KEY (project_id, id_hash)
);
CREATE OR REPLACE FUNCTION deleted_id_hash(key bytea, project_id bigint, distinct_id text) RETURNS bytea
    LANGUAGE sql STABLE RETURN sha256(key || int8send(project_id) || convert_to(distinct_id, 'UTF8'));

-- Keys have their own table, so a project can have several and lose one. The two columns
-- of projects stay for keys that the server creates by itself, and are copied here once:
-- a revoked key keeps its row.
ALTER TABLE projects
    ALTER COLUMN token_hash DROP NOT NULL,
    ALTER COLUMN read_key_hash DROP NOT NULL,
    ADD COLUMN IF NOT EXISTS is_demo boolean NOT NULL DEFAULT false;

CREATE TABLE IF NOT EXISTS project_keys (
    id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    project_id bigint      NOT NULL REFERENCES projects,
    kind       text        NOT NULL CHECK (kind IN ('write', 'read', 'delete')),
    name       text        NOT NULL,
    key_hash   bytea       NOT NULL,
    hint       text        NOT NULL DEFAULT '', -- its last characters, to tell keys apart
    created_at timestamptz NOT NULL DEFAULT now(),
    revoked_at timestamptz,
    UNIQUE (kind, key_hash)
);
ALTER TABLE project_keys
    DROP CONSTRAINT IF EXISTS project_keys_kind_check,
    ADD CONSTRAINT project_keys_kind_check CHECK (kind IN ('write', 'read', 'delete'));

-- The login of the dashboard. There is one admin.
CREATE TABLE IF NOT EXISTS admin (
    only_row      boolean PRIMARY KEY DEFAULT true CHECK (only_row),
    password_hash text NOT NULL
);

CREATE TABLE IF NOT EXISTS sessions (
    token_hash bytea       PRIMARY KEY,
    expires_at timestamptz NOT NULL
);

-- Boards and their charts, which the API calls dashboards and insights, as PostHog does.
CREATE TABLE IF NOT EXISTS dashboards (
    id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    project_id bigint NOT NULL REFERENCES projects,
    name       text   NOT NULL,
    filters    jsonb  NOT NULL -- the dates and property filters of all its charts
);
CREATE INDEX IF NOT EXISTS dashboards_project ON dashboards (project_id);

CREATE TABLE IF NOT EXISTS insights (
    id           bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    dashboard_id bigint NOT NULL REFERENCES dashboards ON DELETE CASCADE,
    name         text   NOT NULL,
    query        jsonb  NOT NULL -- as the query API takes it, but without a dateRange
);
CREATE INDEX IF NOT EXISTS insights_dashboard ON insights (dashboard_id);
