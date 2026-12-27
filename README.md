# meltedfunnel

Self-hosted product analytics, built in measured steps: start naive, break it under
load, fix it, repeat.

**Status:** steps 0 to 4 are done. The dashboard for end users comes later.

| Step | What it is | Ingest held | Slowest query at 10M events |
|---|---|---|---|
| [0](docs/step-0/README.md) | One Postgres table, one insert per event | 25,600 events/s | 1.3 s |
| [1](docs/step-1/README.md) | Two indexes | 12,800 events/s | 0.3 s |
| [2](docs/step-2/README.md) | Many events per commit; a retry is stored once | 51,200 events/s | Not measured again |
| [3](docs/step-3/README.md) | Running totals, weekly partitions, a third index, 4 queries at once | 25,600 events/s | 15 ms |
| [4](docs/step-4/README.md) | ClickHouse answers queries, Postgres accepts events | 25,600 events/s | 43 ms |

From step 2 the load client has 8 CPUs instead of 4. Measured the same way, step 1 held
25,600 events/s.

Step 3 stores fewer events per second when nobody is querying, but holds 12,800 with 16
clients querying, where step 2 stored 576. One of its three runs just missed 25,600.

Step 4 is slower on the queries that step 3 counted in advance, but fast on any other: at 100M
events, a breakdown by browser takes 0.4 s instead of about 7. Queries no longer slow down ingest.

Each step has a git tag, such as `step-0`, and a write-up with its results.

## Run it

You need Docker.

```bash
docker compose up -d --build
```

Send an event:

```bash
curl http://localhost:8000/i/v1/analytics/events \
  -H 'Authorization: Bearer mf_dev_token' \
  -H 'Content-Type: application/json' \
  -d '{
    "created_at": "2026-12-26T12:00:00Z",
    "batch": [{
      "event": "signed_up",
      "uuid": "019b5a00-0000-7000-8000-000000000001",
      "distinct_id": "user_123",
      "timestamp": "2026-12-26T12:00:00Z",
      "properties": {"country": "IL"}
    }]
  }'
```

The API is a subset of [PostHog's capture v1](https://posthog.com/docs/api/capture-v1).
`ok` means the event was committed to Postgres. Events from all requests are committed
together in batches. A worker copies them to ClickHouse about once a second, and queries read
from there, so a new event shows up in them a moment later.

Retrying is safe: a project stores each `uuid` and `timestamp` once, and later copies are
answered `ok` and skipped. Send the same timestamp again when you retry. A database that
already holds duplicates, from a version before this rule, stops the server from starting
until they are deleted.

Count events per day:

```bash
curl http://localhost:8000/api/projects/1/query/ \
  -H 'Authorization: Bearer mf_dev_read_key' \
  -d '{"query": {
    "kind": "TrendsQuery",
    "dateRange": {"date_from": "2026-12-20", "date_to": "2026-12-26"},
    "series": [{"kind": "EventsNode", "event": "signed_up", "math": "total"}]
  }}'
```

Four queries are supported, with field names from PostHog's query API. Any other
field returns `400`, because ignoring a filter would return a wrong number that looks
right.

| Question | How to ask |
|---|---|
| Events per day | `TrendsQuery` as above |
| Active users per week | `"interval": "week"`, `"event": null`, `"math": "dau"` |
| Top values of a property | Add `"trendsFilter": {"display": "ActionsBarValue"}` and `"breakdownFilter": {"breakdown": "country", "breakdown_limit": 10, "breakdown_hide_other_aggregation": true}` |
| One user's latest events | `EventsQuery`, shown below |

```bash
curl http://localhost:8000/api/projects/1/query/ \
  -H 'Authorization: Bearer mf_dev_read_key' \
  -d '{"query": {
    "kind": "EventsQuery",
    "select": ["timestamp", "event", "properties"],
    "properties": [{"key": "distinct_id", "type": "event_metadata", "operator": "exact", "value": "user_123"}],
    "after": "2026-12-01T00:00:00Z",
    "before": "2027-01-01T00:00:00Z"
  }}'
```

Days and weeks are in UTC, and weeks start on Monday.

Postgres keeps the events of five weeks, then ClickHouse has the only copy. Set `KEEP_WEEKS`
to change that, or to `0` to keep everything in both.

## Watch it

```bash
docker compose --profile observability up -d --build
```

Open [the dashboard](http://localhost:3000/d/meltedfunnel-run). It shows load,
latency, the activity of both databases and container resources on one time axis. This profile
mounts the Docker socket, so use it only on your own machine.

For benchmarks, give Docker about 26 GB of memory: Postgres and ClickHouse may
use 8 GB each.

## Load benchmark data

```bash
make load EVENTS=1000000
```

This fills the events table with generated data: 20 projects over 90 days, where a few
projects, users and event names have most of the events. The same `SEED` and `EVENTS`
always give the same events.

It then waits until ClickHouse has them all, checks that both databases hold the same
events, and runs 340 queries over HTTP and compares each answer with one worked out while
generating, without SQL. `make verify` repeats these checks,
but a later `make up` lets Postgres drop these old events, unless you set `KEEP_WEEKS=0`.

If the table already has events, `make load` stops. Add `REPLACE=1` to delete them
all first.

To measure the system, see [bench/README.md](bench/README.md).

## Develop it

You need Go 1.27 or later. `make test` runs the tests against the Postgres
and ClickHouse containers, each in its own temporary databases. `make check` checks formatting and
runs vet.

## Design documents

- [Product requirements](docs/prd.md): what is being built, for whom, and what counts as done.
- [System design](docs/system-design.md): the overall architecture, and step 0 in detail.
- Design of each later step: [1](docs/step-1/design.md), [2](docs/step-2/design.md),
  [3](docs/step-3/design.md) and [4](docs/step-4/design.md). Step 0 has none of its own.
