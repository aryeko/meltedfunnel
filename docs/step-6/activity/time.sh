#!/usr/bin/env bash
# Compares both ways to answer weekly users and retention for the busiest project, on a running server that holds events:
#   time.sh docker exec -i meltedfunnel-clickhouse-1 clickhouse --user meltedfunnel --password meltedfunnel
# Fills the table activity first, unless it is there.
set -euo pipefail
run=("$@") # the last words of the command are options for the client and the benchmark
program=()
while [[ ${#run[@]} -gt 0 && ${run[0]} != --user && ${run[0]} != --host ]]; do program+=("${run[0]}"); run=("${run[@]:1}"); done
cd "$(dirname "$0")"
client() { "${program[@]}" client "${run[@]}" "$@"; }
project=$(client -q "SELECT project_id FROM events_v2 GROUP BY project_id ORDER BY count() DESC LIMIT 1")
query() { sed "s/{project:UInt64}/$project/g; s/{from:Date32}/toDate32('2026-06-30')/g; s/{to:Date32}/toDate32('2026-09-28')/g; s/^--.*//" "$1.sql"; }

if [[ $(client -q "EXISTS activity") == 0 ]]; then
  time client --multiquery <table.sql
fi
client -q "SELECT table, sum(rows), formatReadableSize(sum(bytes_on_disk)) FROM system.parts
  WHERE active AND database = currentDatabase() GROUP BY table ORDER BY table"
for name in unique_users retention; do
  for from in events activity; do
    echo "== $name from $from: $(client --query_plan_join_swap_table=false -q "$(query "${name}_$from")" | cksum)"
    # The settings are those of the server.
    "${program[@]}" benchmark "${run[@]}" -c 1 -i "${QUERIES:-100}" --query_plan_join_swap_table=false \
      --max_memory_usage="${MEMORY:-1572864000}" -q "$(query "${name}_$from" | tr '\n' ' ')" 2>&1 | grep -E '^(50|99)%|queries:|xception' | tail -3
  done
done
