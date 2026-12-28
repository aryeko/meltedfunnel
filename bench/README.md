# Benchmarks

One command reloads the data, runs a benchmark three times and saves what it measured:

```bash
make bench RUN=ingest
```

This deletes every event in the local databases. If the table has events, the first run
stops until you add `REPLACE=1`.

| `RUN` | Question | How |
|---|---|---|
| `ingest` | What event rate holds? | One event per request, doubling the rate every 60 s until it fails |
| `batch` | Do bigger requests help? | The same with 10 and 100 events per request |
| `queries` | How slow is each query at this data size? | Each query alone: once with empty caches, then 100 times |
| `mixed` | Do reads and writes hurt each other? | A fixed event rate with 0, 1, 4 and 16 clients querying. Needs `RATE`: half of what `ingest` held |
| `board` | How long until a dashboard is complete? | Six charts asked for at the same moment, by 1 and then by 4 viewers, 100 times. With `RATE`, for a minute each while events arrive |
| `outage` | Is anything lost while ClickHouse is down? | Three minutes at `RATE`. ClickHouse is killed after the first and started again after the second |
| `failover` | Do charts keep working when a ClickHouse server is lost? | Three minutes at `RATE`, then three more with 16 query clients. One of two servers is killed for 30 s, and later the other |

Options: `EVENTS` (default 1,000,000), `SEED` (1), `REPEATS` (3), `STAGE` (60s),
`START` and `MAX_RATE` for ingest, `CONNECTIONS` (256), and `MONITORING=0` to run without Prometheus and Grafana.
`COMPOSE_FILE` adds more Compose files. `failover` needs the one with two ClickHouse servers:

```bash
COMPOSE_FILE=compose.yaml:compose.copies.yaml RATE=12800 make bench RUN=failover
```

`KEEP=1` lets `queries`, and `board` without `RATE`, use the events that are already stored, such as after an upgrade.

`LOGINS=1` adds a login for three in ten IDs, so that they belong to another ID's person.
It works with `KEEP=1` too, and then `waited` says how long applying them took.

`DIRECT=1` lets `queries` load its events into ClickHouse only, for a dataset that is too large
for Postgres.

`QUERIES` picks what `queries` and `mixed` run, such as `QUERIES=funnel,retention`:

| Name | Query |
|---|---|
| `trend`, `unique_users`, `breakdown`, `timeline` | The four of every step. The default for `mixed` |
| `browsers` | A breakdown by a property that no step counted in advance |
| `funnel`, `retention` | Three steps in 7 days, and weekly retention. With the ones above, the default for `queries` |
| `funnel_5`, `funnel_10` | The 5 and 10 most common events |
| `funnel_twice`, `funnel_again` | The most common event twice, and the two most common ones in turns, 5 steps |
| `person_timeline` | The latest events of all IDs of one person |

`CLIENTS` sets how many query clients run at once: one number for `queries` (1), or one for
each stage of `mixed` (`1,4,16`) or `board` (`1,4`). `COLD=` skips the runs with empty caches.

To find out what limits the server, `POOL_SIZE` (16) sets its database connections, and
`DB_PARAMS` sets Postgres settings for its sessions. `DB_PARAMS=synchronous_commit=off`
shows what waiting for the disk costs. It can lose acknowledged events in a crash, so it
is not a setting to keep. `WRITERS` (4) and `MAX_BATCH` (1000) set how many batches are
written at once and the most events in one. `BATCH_WAIT` (`0s`, no added wait) is how long
the first event of a batch may wait for others, such as `10ms`. `MAX_QUERIES` (4) is how many
queries run at once, so that they leave CPU for storing events. `QUERY_CACHE` (`0s`, so that
every question is worked out) is how long the server keeps answers. `board` with
`QUERY_CACHE=5s` opens each board twice, and waits until the server has forgotten its answers
before the next one. `QUERY_MEMORY_MB` (1500) limits the memory of one
query, and 0 sets no limit. `report.json` records all
of these.

A wait also lowers what the client can send: 256 connections that each wait 10 ms are at
most 25,600 requests a second. Raise `CONNECTIONS` to see past that.

`CPUS` (4) caps the server and each database. Published results use 4, and `report.json` doesn't record it.

`BENCH_CPUS` (4) caps the client in Docker. If a run is invalid because the generator fell
behind, raise it, and compare only runs that used the same value.

`REPEAT_EVERY=20` sends every 20th request a second time instead of a new one, as a
client does that got no answer. Each of its events must still be stored once.

## Where the load comes from

By default the client runs in Docker, next to the server. `CLIENT` changes that:

| `CLIENT` | The client runs |
|---|---|
| `docker` | In Docker, on the same machine |
| `local` | On the same machine, outside Docker. Needs Go |
| `ssh` | On another machine, over SSH. Needs Go here, nothing there |

```bash
CLIENT=ssh SSH_HOST=user@other-machine SERVER_BIND=192.168.1.10 bench/run.sh ingest
```

`SERVER_BIND` is this machine's own address on the network. **While the run lasts, anyone
on that network can reach the server**, and its keys are public, so use a network you
trust. The databases, Prometheus and the client's metrics go through SSH and stay private.
`SSH_OPTS` adds options to `ssh`.

Every run first times 500 requests that never reach the database, one at a time. The
result, `network` in the report, is the part of each latency that the server's work does
not explain. On a slow network, `CONNECTIONS` limits the rate too: 256 requests at 8 ms
each is at most 32,000 requests a second.

On Linux, Prometheus reads the metrics of a client outside Docker through Docker's bridge.
If a firewall blocks that, allow port 9467 from Docker's networks or add `MONITORING=0`.

## When something fails

- **Ingest** fails at the first stage where p99 is over 250 ms, more than 0.1% of events
  are not `ok`, or less than 99% of the events sent are committed before the stage ends.
- **A query** fails when its warm p99 is over 1 s. The server stops any query at 60 s.
- **A run is invalid** if the generator falls behind its own schedule. That says nothing
  about the server.

## How it measures

- Events are sent on schedule even when the server is slow, and latency counts from the
  scheduled time. Waiting for each answer first would hide the queue.
- At most `CONNECTIONS` requests are open at once. When a stage ends, requests still waiting are
  not sent, and count as failed with the time they had waited.
- A p99 needs at least 100 samples.
- Every query answer is compared with the expected one.
- After an ingest run, the rows in Postgres are counted. A run fails if there are fewer
  than the server acknowledged, or more than were sent. An event sent twice counts once.
- It then waits until every event is in ClickHouse, which `report.json` records as
  `catch_up_seconds`. Both databases must hold the same number of events and the same
  `uuid`s, for each project and week. With two ClickHouse servers, this is checked on each.
- Loading writes to Postgres directly. The server then copies the events to ClickHouse the
  way it copies those from before an upgrade: in ranges of the table, not by transaction.
- Postgres drops no old weeks during a benchmark (`KEEP_WEEKS=0`), because the data is from
  July to September 2026.
- `queries` empties the operating system's cache for all of Docker, using a privileged
  container.

## Results

Each run gets a folder in `bench/out/results/`, which git ignores:

| File | Holds |
|---|---|
| `report.json` | Results, with hardware, commit, dataset and the settings and sizes of both databases |
| `requests-<stage>.csv.gz` | Every request: scheduled time, latency and result |
| `series.csv` | The main dashboard series, one row per second |
| `plan-<query>.txt` | What ClickHouse read for each query and how much memory it used, from warm query runs |

Published numbers come from `report.json`. The dashboard link printed after a run
explains them: it shows load, latency, both databases and the machine on one time axis, with
each run marked by name. The timeline at the top shows when each run started and ended,
and the "Benchmark stages" switch marks the stages too.
