#!/usr/bin/env bash
# Runs one benchmark REPEATS times, each from freshly loaded data.
# Usage: bench/run.sh ingest | batch | queries | mixed | board | outage | failover
set -euo pipefail
cd "$(dirname "$0")/.."

run=${1:-}
EVENTS=${EVENTS:-1000000}
SEED=${SEED:-1}
REPEATS=${REPEATS:-3}
STAGE=${STAGE:-60s}
START=${START:-}
MONITORING=${MONITORING:-1}
RATE=${RATE:-}
MAX_RATE=${MAX_RATE:-409600}
CLIENT=${CLIENT:-docker}
CONNECTIONS=${CONNECTIONS:-256}
REPEAT_EVERY=${REPEAT_EVERY:-0}
QUERIES=${QUERIES:-}
CLIENTS=${CLIENTS:-}

case $run in
  ingest | batch | queries | board) ;;
  mixed | outage | failover) : "${RATE:?set RATE to half of the rate that the ingest run held}" ;;
  *) sed -n '2,3p' "$0" >&2; exit 2 ;;
esac

describe_machine='if [ "$(uname)" = Darwin ]; then
  echo "$(sysctl -n machdep.cpu.brand_string), $(($(sysctl -n hw.memsize) >> 30)) GB, macOS $(sw_vers -productVersion)"
else
  echo "$(awk -F": " "/model name/ { print \$2; exit }" /proc/cpuinfo), $(free -g | awk "/Mem/ { print \$2 }") GB, $(uname -sr)"
fi'

export BENCH_USER="$(id -u):$(id -g)"
export GIT_COMMIT="$(git describe --always --dirty --abbrev=12)"
export HOST_INFO="$(sh -c "$describe_machine"); Docker $(docker info --format '{{.ServerVersion}}, {{.NCPU}} CPUs, {{.MemTotal}} bytes')"
# KEEP_WEEKS=0 keeps the benchmark's events, which are months old, in Postgres too, so that
# both databases can be compared after a run.
export POOL_SIZE=${POOL_SIZE:-16} DB_PARAMS=${DB_PARAMS:-} WRITERS=${WRITERS:-4} MAX_BATCH=${MAX_BATCH:-1000} BATCH_WAIT=${BATCH_WAIT:-0s} MAX_QUERIES=${MAX_QUERIES:-4} QUERY_CACHE=${QUERY_CACHE:-0s} QUERY_MEMORY_MB=${QUERY_MEMORY_MB:-1500} KEEP_WEEKS=0
export SERVER_SETTINGS="POOL_SIZE=$POOL_SIZE DB_PARAMS=$DB_PARAMS WRITERS=$WRITERS MAX_BATCH=$MAX_BATCH BATCH_WAIT=$BATCH_WAIT MAX_QUERIES=$MAX_QUERIES QUERY_CACHE=$QUERY_CACHE QUERY_MEMORY_MB=$QUERY_MEMORY_MB KEEP_WEEKS=$KEEP_WEEKS"
mkdir -p bench/out

case $CLIENT in
  docker | local) ;;
  ssh)
    : "${SSH_HOST:?set SSH_HOST to user@host}" "${SERVER_BIND:?set SERVER_BIND to the address of this machine on the network}"
    export SERVER_BIND
    sockets="$(mktemp -d /tmp/bench.XXXXXX)"
    tunnel="$sockets/tunnel"
    # Afterwards the server is reachable only from this machine again.
    cleanup() {
      ssh -S "$tunnel" -O exit "$SSH_HOST" || true
      rm -rf "$sockets"
      unset SERVER_BIND
      docker compose up -d server
    }
    trap cleanup EXIT
    ;;
  *) echo "CLIENT must be docker, local or ssh" >&2; exit 2 ;;
esac

if [[ $MONITORING == 1 ]]; then
  docker compose --profile observability up -d --build
  docker compose kill -s HUP prometheus # reads its configuration again
else
  export BENCH_PROMETHEUS_URL=
  docker compose --profile observability stop collector prometheus grafana
  docker compose up -d --build
fi
docker compose build bench

# --use-aliases lets Prometheus find the container by name.
bench() { docker compose run --rm -T --use-aliases bench "$@"; }

# client_env sets client_vars for a load client outside Docker, which reaches
# everything through published ports. Arguments: data directory, server, client, and
# the address that the client serves its metrics on.
client_env() {
  local prometheus=http://127.0.0.1:9090
  [[ $MONITORING == 1 ]] || prometheus=
  client_vars=(
    DATABASE_URL=postgres://meltedfunnel:meltedfunnel@127.0.0.1:5433/meltedfunnel
    CLICKHOUSE_URL=clickhouse://meltedfunnel:meltedfunnel@127.0.0.1:9001/meltedfunnel
    DATASET_FILE="$1/dataset.json"
    SERVER_URL="http://$2:8000"
    CLIENT_INFO="$3"
    PROMETHEUS_URL="$prometheus"
    METRICS_ADDR="$4:9467"
    GIT_COMMIT="$GIT_COMMIT"
    HOST_INFO="$HOST_INFO"
    SERVER_SETTINGS="$SERVER_SETTINGS"
  )
}

# Prometheus reads the metrics of a client outside Docker at host.docker.internal.
# Docker Desktop connects that to this machine's loopback address. On Linux it is the
# address of Docker's bridge, which other machines are not given a route to.
metrics_host=127.0.0.1
if [[ $CLIENT != docker && $(uname) == Linux && $(docker info --format '{{.OperatingSystem}}') != "Docker Desktop" ]]; then
  metrics_host="$(docker network inspect bridge --format '{{(index .IPAM.Config 0).Gateway}}')"
fi

# measure runs the load client: in Docker, on this machine outside Docker, or on
# another machine over SSH.
case $CLIENT in
  docker) measure() { bench "$@"; } ;;
  local)
    CGO_ENABLED=0 go build -o bench/out/bench ./cmd/bench
    client_env "$PWD/bench/out" 127.0.0.1 "outside Docker, on the same machine" "$metrics_host"
    measure() { env "${client_vars[@]}" bench/out/bench "$@"; }
    ;;
  ssh)
    # Load goes straight to the server. The tunnel carries only what surrounds a
    # run: the databases and Prometheus for the client, and its metrics for Prometheus.
    ssh -f -N -M -S "$tunnel" -o BatchMode=yes -o ExitOnForwardFailure=yes ${SSH_OPTS:-} \
      -R 127.0.0.1:5433:127.0.0.1:5433 -R 127.0.0.1:9001:127.0.0.1:9001 -R 127.0.0.1:9090:127.0.0.1:9090 \
      -L "$metrics_host:9467:127.0.0.1:9467" "$SSH_HOST"
    remote() { ssh -S "$tunnel" -o BatchMode=yes "$SSH_HOST" "$@"; }

    read -r os arch <<<"$(remote uname -sm </dev/null)"
    case $arch in x86_64) arch=amd64 ;; aarch64) arch=arm64 ;; esac
    CGO_ENABLED=0 GOOS="$(tr '[:upper:]' '[:lower:]' <<<"$os")" GOARCH=$arch \
      go build -o bench/out/bench-remote ./cmd/bench
    dir="$(remote 'mkdir -p ~/.cache/meltedfunnel-bench && cd ~/.cache/meltedfunnel-bench && pwd' </dev/null)"
    remote "rm -f '$dir/bench' && cat > '$dir/bench' && chmod +x '$dir/bench'" <bench/out/bench-remote
    client_env "$dir" "$SERVER_BIND" "$(remote "$describe_machine" </dev/null), over the network" 127.0.0.1

    awake=
    [[ $os == Darwin ]] && awake="caffeinate -i"
    measure() {
      local failed=0
      remote "cat > '$dir/dataset.json'" <bench/out/dataset.json
      remote "$awake $(printf '%q ' env "${client_vars[@]}" "$dir/bench" "$@")" </dev/null || failed=$?
      # Copies the results here, also those of a run that failed.
      remote "cd '$dir' && mkdir -p results && tar -cf - results && rm -r results" </dev/null | tar -xf - -C bench/out
      return $failed
    }
    ;;
esac

# The first load refuses to delete existing events unless REPLACE=1.
replace=
[[ ${REPLACE:-} == 1 ]] && replace=-replace
logins=
[[ ${LOGINS:-} == 1 ]] && logins=-logins
direct=
[[ ${DIRECT:-} == 1 ]] && direct=-direct
load() {
  docker compose stop server # it would copy events while they are replaced
  bench load -events "$EVENTS" -seed "$SEED" $logins $direct $replace
  replace=-replace
  docker compose up -d server
  bench verify
}

# Restarting the databases empties their own caches. The second command empties the
# operating system's, for all of Docker.
databases="postgres $(docker compose config --services | grep '^clickhouse' | xargs)"
empty_caches() {
  docker compose stop server $databases
  docker run --rm --privileged alpine:3.23 sh -c 'sync; echo 3 > /proc/sys/vm/drop_caches'
  docker compose up -d --wait $databases
  docker compose up -d server
}

# Queries change nothing, and neither does a board without RATE, so one load is enough. KEEP=1 uses the events that are already
# there, such as after an upgrade. They must be those of EVENTS and SEED.
read_only=
[[ $run == queries || $run == board && -z $RATE ]] && read_only=1
if [[ $read_only == 1 && ${KEEP:-} == 1 ]]; then
  bench load -events "$EVENTS" -seed "$SEED" $logins $direct -keep
  bench verify
elif [[ $read_only == 1 ]]; then
  load
fi
for ((i = 1; i <= REPEATS; i++)); do
  echo "== $run, repeat $i of $REPEATS"
  case $run in
    ingest)
      load
      measure ingest -connections "$CONNECTIONS" -repeat-every "$REPEAT_EVERY" -batch 1 -start "${START:-100}" -stage "$STAGE" -max "$MAX_RATE"
      ;;
    batch)
      load
      measure ingest -connections "$CONNECTIONS" -repeat-every "$REPEAT_EVERY" -batch 10 -start "${START:-100}" -stage "$STAGE" -max "$MAX_RATE"
      load
      # 100 events a second would be one request a second: too few for a p99.
      measure ingest -connections "$CONNECTIONS" -repeat-every "$REPEAT_EVERY" -batch 100 -start "${START:-400}" -stage "$STAGE" -max "$MAX_RATE"
      ;;
    queries)
      for query in ${COLD-$(tr , " " <<<"${QUERIES:-trend,unique_users,breakdown,timeline,browsers,funnel,retention}")}; do
        empty_caches
        measure cold -query "$query"
      done
      measure warm -query "$QUERIES" -clients "$CLIENTS"
      ;;
    mixed)
      load
      measure mixed -connections "$CONNECTIONS" -repeat-every "$REPEAT_EVERY" -rate "$RATE" -query "$QUERIES" -clients "$CLIENTS" -stage "$STAGE"
      ;;
    board)
      [[ $read_only == 1 ]] || load
      measure board -connections "$CONNECTIONS" -rate "${RATE:-0}" -clients "$CLIENTS" -stage "$STAGE" -cache "$QUERY_CACHE"
      ;;
    outage)
      load
      # ClickHouse is killed after a minute, and started again a minute later.
      (sleep 60; docker compose kill clickhouse; sleep 60; docker compose up -d clickhouse) &
      measure ingest -connections "$CONNECTIONS" -batch 1 -start "$RATE" -max "$RATE" -stage 180s
      wait
      ;;
    failover)
      load
      # Needs compose.copies.yaml. The first 180 s have no queries. Then clients query while
      # one ClickHouse server is killed for half a minute, and later the other one.
      (
        sleep 215; docker compose kill clickhouse-2; sleep 30; docker compose up -d clickhouse-2
        sleep 45; docker compose kill clickhouse; sleep 30; docker compose up -d clickhouse
      ) &
      measure mixed -connections "$CONNECTIONS" -rate "$RATE" -query "$QUERIES" -clients "${CLIENTS:-16}" -stage 180s
      wait
      ;;
  esac
done
echo "results are in bench/out/results"
