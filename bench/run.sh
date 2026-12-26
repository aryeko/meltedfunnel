#!/usr/bin/env bash
# Runs one benchmark REPEATS times, each from freshly loaded data.
# Usage: bench/run.sh ingest | batch | queries | mixed
set -euo pipefail
cd "$(dirname "$0")/.."

run=${1:-}
EVENTS=${EVENTS:-1000000}
SEED=${SEED:-1}
REPEATS=${REPEATS:-3}
STAGE=${STAGE:-60s}
MONITORING=${MONITORING:-1}
RATE=${RATE:-}
MAX_RATE=${MAX_RATE:-409600}

case $run in
  ingest | batch | queries) ;;
  mixed) : "${RATE:?set RATE to half of the rate that the ingest run held}" ;;
  *) sed -n '2,3p' "$0" >&2; exit 2 ;;
esac

export BENCH_USER="$(id -u):$(id -g)"
export GIT_COMMIT="$(git describe --always --dirty --abbrev=12)"
if [[ $(uname) == Darwin ]]; then
  machine="$(sysctl -n machdep.cpu.brand_string), $(($(sysctl -n hw.memsize) >> 30)) GB, macOS $(sw_vers -productVersion)"
else
  machine="$(awk -F': ' '/model name/ { print $2; exit }' /proc/cpuinfo), $(free -g | awk '/Mem/ { print $2 }') GB, $(uname -sr)"
fi
export HOST_INFO="$machine; Docker $(docker info --format '{{.ServerVersion}}, {{.NCPU}} CPUs, {{.MemTotal}} bytes')"

if [[ $MONITORING == 1 ]]; then
  docker compose --profile observability up -d --build
  docker compose kill -s HUP prometheus # reads its configuration again
else
  export BENCH_PROMETHEUS_URL=
  docker compose --profile observability stop collector prometheus grafana
  docker compose up -d --build
fi
docker compose build bench
mkdir -p bench/out

# --use-aliases lets Prometheus find the container by name.
bench() { docker compose run --rm -T --use-aliases bench "$@"; }

# The first load refuses to delete existing events unless REPLACE=1.
replace=
[[ ${REPLACE:-} == 1 ]] && replace=-replace
load() {
  bench load -events "$EVENTS" -seed "$SEED" $replace
  replace=-replace
  docker compose restart server
  bench verify
}

# Restarting Postgres empties its own cache. The second command empties the
# operating system's, for all of Docker.
empty_caches() {
  docker compose stop server postgres
  docker run --rm --privileged alpine:3.23 sh -c 'sync; echo 3 > /proc/sys/vm/drop_caches'
  docker compose up -d --wait postgres
  docker compose up -d server
}

[[ $run == queries ]] && load # queries change nothing, so one load is enough
for ((i = 1; i <= REPEATS; i++)); do
  echo "== $run, repeat $i of $REPEATS"
  case $run in
    ingest)
      load
      bench ingest -batch 1 -stage "$STAGE" -max "$MAX_RATE"
      ;;
    batch)
      load
      bench ingest -batch 10 -stage "$STAGE" -max "$MAX_RATE"
      load
      # 100 events a second would be one request a second: too few for a p99.
      bench ingest -batch 100 -start 400 -stage "$STAGE" -max "$MAX_RATE"
      ;;
    queries)
      for query in trend unique_users breakdown timeline; do
        empty_caches
        bench cold -query "$query"
      done
      bench warm
      ;;
    mixed)
      load
      bench mixed -rate "$RATE" -stage "$STAGE"
      ;;
  esac
done
echo "results are in bench/out/results"
