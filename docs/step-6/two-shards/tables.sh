#!/usr/bin/env bash
# Prints the tables of one shard, made from the server's own: events_half holds half of the events,
# events_v2 stands for both halves, and person_links holds all links on each shard.
set -euo pipefail
cd "$(dirname "$0")/../../../internal/clickhouse"
echo "CREATE DATABASE shards; USE shards;"
sed 's/EXISTS events_v2/EXISTS events_half/' schema.sql; echo ";"
cat links.sql; echo ";"
echo "CREATE TABLE events_v2 AS events_half
    ENGINE = Distributed('halves', 'shards', 'events_half', cityHash64(project_id, distinct_id));"
