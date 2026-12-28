#!/usr/bin/env bash
# Replays one step on your machine: the code of its tag, the same data and the same three
# tests for every step. docs/lab.md says what to look for.
# Usage: bench/lab.sh 0 | 1 | 2 | 3 | 4 | 5 | compare | down
# LABEL=name keeps the results of a changed run next to those of the step.
set -euo pipefail
cd "$(dirname "$0")/.."
root=$PWD
lab=$root/bench/out/lab

EVENTS=${EVENTS:-1000000}
RATE=${RATE:-3200}
STAGE=${STAGE:-15s}
export COMPOSE_PROJECT_NAME=meltedfunnel-lab

# Without a Compose file, this removes only what the lab started, whichever step that was.
down() { (cd / && docker compose -p "$COMPOSE_PROJECT_NAME" down -v --remove-orphans); }

compare() {
  docker build -q --target bench -t meltedfunnel-lab-compare . >/dev/null
  mkdir -p "$lab/results"
  docker run --rm -v "$lab/results:/results:ro" meltedfunnel-lab-compare compare /results
}

case ${1:-} in
  [0-5]) step=$1 ;;
  compare) compare; exit ;;
  down) down; exit ;;
  *) sed -n '2,5p' "$0" >&2; exit 2 ;;
esac

if [[ -n "$(docker ps -q --filter label=com.docker.compose.project=meltedfunnel)" ]]; then
  echo "meltedfunnel is running and uses the same ports. Stop it first with: make down" >&2
  exit 1
fi
cpus=$(docker info --format '{{.NCPU}}')
if ((cpus < 4)); then
  echo "Docker has $cpus CPUs. The containers need at least 4." >&2
  exit 1
fi

# The step's code goes into a folder of its own, so your working copy stays as it is.
tag=step-$step
dir=$lab/$tag
if [[ ! -e $dir/compose.yaml ]]; then
  git rev-parse -q --verify "refs/tags/$tag" >/dev/null || git fetch --depth 1 origin "refs/tags/$tag:refs/tags/$tag"
  git worktree prune
  git worktree add --detach "$dir" "$tag"
fi
down
cd "$dir"

export BENCH_USER="$(id -u):$(id -g)" GIT_COMMIT=$tag KEEP_WEEKS=0
export HOST_INFO="$(uname -sm); Docker $(docker info --format '{{.ServerVersion}}, {{.NCPU}} CPUs, {{.MemTotal}} bytes')"
# Grafana finds a container's name between the project's name and its number.
dashboard=observability/grafana/dashboards/run.json
sed 's/meltedfunnel-(/meltedfunnel-lab-(/g' "$dashboard" >"$dashboard.lab"
mv "$dashboard.lab" "$dashboard"
mkdir -p bench/out
rm -rf bench/out/results
docker compose --profile observability up -d --build
docker compose build bench
bench() { docker compose run --rm -T --use-aliases bench "$@"; }

echo "== $tag: loading $EVENTS events"
docker compose stop server
logins=
[[ $step == 5 ]] && logins=-logins # gives three in ten people several IDs
bench load -events "$EVENTS" -seed 1 $logins
docker compose up -d server
bench verify
echo "== $tag, test 1 of 3: each query alone"
bench warm
echo "== $tag, test 2 of 3: $RATE events per second, with 0, 1, 4 and 16 clients querying"
bench mixed -rate "$RATE" -stage "$STAGE"
echo "== $tag, test 3 of 3: twice as many events per second, until it fails"
bench ingest -start 1600 -stage "$STAGE"

results=$lab/results/$tag${LABEL:+-$LABEL}
rm -rf "$results" # of an earlier run with the same name
mkdir -p "$lab/results"
cp -R bench/out/results "$results"

cat <<END

$tag is still running, so you can look around:
  Grafana    http://localhost:3000/d/meltedfunnel-run
  Postgres   docker exec -it $COMPOSE_PROJECT_NAME-postgres-1 psql -U meltedfunnel
  The code   $dir

Compare the steps that you ran with: make lab-compare
Remove the lab's containers and data with: make lab-down
END
