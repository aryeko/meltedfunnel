#!/usr/bin/env bash
# Loads EVENTS events with logins into two empty shards. Afterwards, measure as with one server:
#   KEEP=1 DIRECT=1 LOGINS=1 REPEATS=1 COLD= bench/run.sh queries
set -euo pipefail
cd "$(dirname "$0")/../../.."
EVENTS=${EVENTS:?how many events, such as 300000000}
export KEEP_WEEKS=0
client() { docker compose exec -T "$1" clickhouse-client --user meltedfunnel --password meltedfunnel "${@:2}"; }

docker compose up -d --build --wait postgres clickhouse clickhouse-2
for shard in clickhouse clickhouse-2; do
  docs/step-6/two-shards/tables.sh | client "$shard" --multiquery
done
docker compose build bench
docker compose run --rm -T bench load -events "$EVENTS" -logins -direct
# The server copies the logins, and sends the links to the first shard only.
docker compose up -d --build server
docker compose run --rm -T bench verify || echo "wrong answers are expected until the second shard has the links"
client clickhouse-2 -q "INSERT INTO shards.person_links SELECT * FROM remote('clickhouse:9000', shards.person_links, 'meltedfunnel', 'meltedfunnel')"
docker compose run --rm -T bench verify
for shard in clickhouse clickhouse-2; do
  client "$shard" -q "SELECT hostName(), (SELECT count() FROM shards.events_half), (SELECT count() FROM shards.person_links FINAL)"
done
