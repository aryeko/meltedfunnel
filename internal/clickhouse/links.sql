-- Which person an ID belongs to, if not to one of its own. A copy of person_links in Postgres.
CREATE TABLE IF NOT EXISTS person_links (
    project_id  UInt64,
    distinct_id String,
    person_id   String,
    version     Int64
) ENGINE = ReplacingMergeTree(version) -- keeps the latest version of each ID
ORDER BY (project_id, distinct_id)
SETTINGS fsync_after_insert = 1, fsync_part_directory = 1
