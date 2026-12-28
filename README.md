# meltedfunnel

Self-hosted product analytics, built in measured steps: start naive, break it under
load, fix it, repeat.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/images/dashboard-dark.png">
  <img alt="A board: people by signup week as a city of blocks, with a funnel, signups per week and countries below" src="docs/images/dashboard-light.png">
</picture>

**Status:** steps 0 to 5 and the dashboard are done.

| Step | What it is | Ingest held | Slowest query at 10M events |
|---|---|---|---|
| [0](docs/step-0/README.md) | One Postgres table, one insert per event | 25,600 events/s | 1.3 s |
| [1](docs/step-1/README.md) | Two indexes | 12,800 events/s | 0.3 s |
| [2](docs/step-2/README.md) | Many events per commit; a retry is stored once | 51,200 events/s | Not measured again |
| [3](docs/step-3/README.md) | Running totals, weekly partitions, a third index, 4 queries at once | 25,600 events/s | 15 ms |
| [4](docs/step-4/README.md) | ClickHouse answers queries, Postgres accepts events | 25,600 events/s | 43 ms |
| [5](docs/step-5/README.md) | Funnels, retention, and several IDs per person | Not measured again | 61 ms |

From step 2 the load client has 8 CPUs instead of 4. Measured the same way, step 1 held
25,600 events/s.

Step 3 stores fewer events per second when nobody is querying, but holds 12,800 with 16
clients querying, where step 2 stored 576. One of its three runs just missed 25,600.

Step 4 is slower on the queries that step 3 counted in advance, but fast on any other: at 100M
events, a breakdown by browser takes 0.4 s instead of about 7. Queries no longer slow down ingest.

Step 5's slowest query is a funnel with 10 steps. At 100M events, a three-step funnel takes 0.24 s
and weekly retention 0.57 s.

Each step has a git tag, such as `step-0`, and a write-up with its results.

## Run it

You need Docker.

```bash
docker compose up -d --build
```

To look around with made-up data first, start it with `DEMO_DATA=1 docker compose up -d --build`.
This adds a project with the last 26 weeks of a small app, once. `docker compose logs server`
shows its ID, which is 2 on a new install, and its read key is `mf_demo_read_key`. Nothing else
can be sent to it.

The first start makes up a password for the admin and shows it once in `docker compose logs server`.
Set `ADMIN_PASSWORD` to choose it yourself, or to replace one that you lost, which also ends all
sessions.

Open http://localhost:8000 and log in. A project without events shows how to send the first one.

## Look at it

| Page | What it is for |
|---|---|
| Overview | Boards of charts that share dates and filters. "Keep this view" saves them on the board |
| Explore | One question at a time: a trend, a breakdown, a funnel, retention or weekly people. Save it to a board, or copy it as an API call |
| People | The latest events, and everything one person did, found by any of their IDs |
| Settings | Keys and projects |

The address holds the whole view, so a copied link shows someone else with the password the same thing.
Days and weeks are in UTC, and "last 12 weeks" means 12 finished weeks.

![A funnel in Explore](docs/images/dashboard-funnel.png)

Everything on these pages comes from the API below, so a script can ask for it too.

## Send and ask with the API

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

These queries are supported, with field names from PostHog's query API. Any other
field returns `400`, because ignoring a filter would return a wrong number that looks
right.

| Question | How to ask |
|---|---|
| Events per day | `TrendsQuery` as above |
| Active users per week | `"interval": "week"`, `"event": null`, `"math": "dau"` |
| Top values of a property | Add `"trendsFilter": {"display": "ActionsBarValue"}` and `"breakdownFilter": {"breakdown": "country", "breakdown_limit": 10, "breakdown_hide_other_aggregation": true}` |
| One user's latest events | `EventsQuery`, shown below. Without `properties`, everyone's. `"event"` keeps one name, and `"orderBy": ["timestamp ASC"]` starts with the oldest. `"offset": 100` continues after the first 100 |
| Funnel | `FunnelsQuery`, shown below |
| Weekly retention | `RetentionQuery`, shown below |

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

How many people view a page, then sign up, then order, within 7 days of the view:

```bash
curl http://localhost:8000/api/projects/1/query/ \
  -H 'Authorization: Bearer mf_dev_read_key' \
  -d '{"query": {
    "kind": "FunnelsQuery",
    "dateRange": {"date_from": "2026-12-01", "date_to": "2026-12-31"},
    "series": [
      {"kind": "EventsNode", "event": "page_viewed"},
      {"kind": "EventsNode", "event": "signed_up"},
      {"kind": "EventsNode", "event": "order_completed"}
    ],
    "funnelsFilter": {"funnelWindowInterval": 7, "funnelWindowIntervalUnit": "day"}
  }}'
```

How many of the people who first signed up in each week came back in later weeks:

```bash
curl http://localhost:8000/api/projects/1/query/ \
  -H 'Authorization: Bearer mf_dev_read_key' \
  -d '{"query": {
    "kind": "RetentionQuery",
    "dateRange": {"date_from": "2026-11-30", "date_to": "2026-12-27"},
    "retentionFilter": {
      "period": "Week",
      "totalIntervals": 8,
      "retentionType": "retention_first_ever_occurrence",
      "targetEntity": {"id": "signed_up", "type": "events"},
      "returningEntity": {"id": null, "type": "events"}
    }
  }}'
```

Trends, breakdowns, funnels and retention accept filters on event properties. Add them next
to `kind`:

```json
"properties": [
  {"key": "country", "type": "event", "operator": "exact", "value": "DE"},
  {"key": "browser", "type": "event", "operator": "is_not", "value": "Safari"}
]
```

All filters must match. They pick events, not people: in a funnel, the event of every step has
to match. `is_not` also keeps events that don't have the property. Values are compared as
text, so write a number as `"7"`.

Days and weeks are in UTC, and weeks start on Monday.

The answer to a trend, breakdown, funnel or retention is kept in memory for a minute. If
someone asks the same again, the answer has `"is_cached": true` and `last_refresh`, the time it
was worked out. Add `"refresh": "force_blocking"` next to `query` for a new one. `QUERY_CACHE`
sets how long answers are kept, and `0s` turns this off.

To see which events and properties a project has, the most common first:

```bash
curl http://localhost:8000/api/projects/1/event_definitions/ \
  -H 'Authorization: Bearer mf_dev_read_key'
curl -G http://localhost:8000/api/projects/1/property_definitions/ \
  -H 'Authorization: Bearer mf_dev_read_key' \
  --data-urlencode 'event_names=["signed_up"]'
```

Without `event_names`, the second one returns the properties of all events. Both return at most
1,000 names.

## One person, several IDs

Before someone logs in, an app sends their events with a random ID. When they log in, send
`$identify` with the known ID and the random one:

```json
{"event": "$identify", "distinct_id": "user_123", "properties": {"$anon_distinct_id": "anon-7"}}
```

From about a second later, active users, funnels and retention count both IDs as one person,
also for past events. An `EventsQuery` with `"personId": "user_123"` in place of
`properties` returns the events of all their IDs.

To see all IDs of a person, when they were first and last seen, and how many events they have,
ask with any of them:

```bash
curl 'http://localhost:8000/api/projects/1/persons/?distinct_id=anon-7' \
  -H 'Authorization: Bearer mf_dev_read_key'
```

An ID that already belongs to a known user is not merged into another one, so two people
who share a computer stay two people.

## Projects, keys and boards

These need the admin's session instead of a key:

```bash
curl -c cookies http://localhost:8000/api/login -d '{"password": "..."}'
curl -b cookies http://localhost:8000/api/projects/ -d '{"name": "My app"}'
```

| Path under `/api/projects/` | What it has |
|---|---|
| | All projects. A new one comes with a write key |
| `1/keys/` | Keys that send events (`"kind": "write"`) or ask questions (`"read"`). `DELETE` ends one at once |
| `1/dashboards/` | Boards: `filters` holds the dates and property filters of all their charts |
| `1/insights/` | Charts: a `query` as above without its `dateRange`, because the dates are the board's |

A key is shown once, in the answer that creates it. A session also opens all queries above. It
lasts 30 days, and after 10 wrong passwords in a minute, nobody can log in until the next one.

## Storage and limits

Postgres keeps the events of five weeks, then ClickHouse has the only copy. Set `KEEP_WEEKS`
to change that, or to `0` to keep everything in both.

To keep a second copy of all events in ClickHouse, see
[Two ClickHouse servers](#two-clickhouse-servers).

One query may use 1,500 MB of ClickHouse's memory. Over that it returns `422`. Set
`QUERY_MEMORY_MB` to change it.

**Upgrading from a version before properties were split.** The new server converts the events in
ClickHouse when it starts, one month at a time. It can be stopped and started again. 100 million
events took 4 minutes on an Apple M5 Max. Have one and a half times as much free disk as ClickHouse
uses, because files that it merges meanwhile are only deleted later. Until it is done, queries
return `503`. New events are accepted and show up afterwards. There is no way back to the older
version, so make a backup of both databases first.

## Two ClickHouse servers

With one ClickHouse server, losing its disk loses every event older than Postgres keeps. A second
server holds a copy of all events and answers queries too:

```bash
docker compose -f compose.yaml -f compose.copies.yaml up -d --build
```

This also starts three small Keepers, which record what each server has. An install that has one
server is converted when the server starts, and its events are then copied to the second one.
**Back up first**: there is no automatic way back to one server. A version from before properties
were split has to be upgraded with one server first, and can get the second one afterwards.

- **One server stops:** queries go to the other one, and new events are still copied. When it
  returns, it fetches what it missed before it answers queries again.
- **One server loses its disk:** start it empty under the same name. It is filled from the other one.
- **Both, or two Keepers, stop:** events are still accepted and wait in Postgres.
- **A server dies with a batch that the other one had not fetched yet:** charts stop updating until
  the server is back or replaced. The events are still in Postgres, and are copied from there.
- **Only a server that is still being filled is up:** queries return an error, not a number that
  leaves out events.
- **Postgres is still a single server.** While it is down, no new events are accepted.

On one machine this protects against a lost container or volume, not a lost machine. For that,
run the servers and Keepers on different machines, and list all ClickHouse servers in
`CLICKHOUSE_URL`, separated by commas.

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
events, and runs 1,020 queries over HTTP and compares each answer with one worked out while
generating, without SQL. `make verify` repeats these checks,
but a later `make up` lets Postgres drop these old events, unless you set `KEEP_WEEKS=0`.

If the table already has events, `make load` stops. Add `REPLACE=1` to delete them
all first.

To measure the system, see [bench/README.md](bench/README.md).

## Develop it

You need Go 1.27 or later, and Node 22 or later for the dashboard. `make test` runs the Go tests
against the Postgres and ClickHouse containers, each in its own temporary databases. `make check`
checks the formatting and types of both, and runs the dashboard's unit tests.

The dashboard is in `web/`. `make up` builds it into the server. To see changes at once, start the
server and then Vite, which passes API calls on to it:

```bash
cd web && npm ci && npm run dev
```

`make e2e` tests the dashboard in Chrome against a running server with `DEMO_DATA=1` and the same
`ADMIN_PASSWORD`. It creates a few projects there. Without Chrome, run `npx playwright install chromium` in
`web/` first. To run the server without Docker, build the pages with `make web` before it.

## Design documents

- [Product requirements](docs/prd.md): what is being built, for whom, and what counts as done.
- [System design](docs/system-design.md): the overall architecture, and step 0 in detail.
- Design of each later step: [1](docs/step-1/design.md), [2](docs/step-2/design.md),
  [3](docs/step-3/design.md) and [4](docs/step-4/design.md). Step 0 has none of its own.
- [Dashboard design](docs/dashboard/design.md): the screens for users, and what they need from the API.
- [Dashboard under load](docs/dashboard/README.md): how long a board of six charts takes, and what a cache does.
