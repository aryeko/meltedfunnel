# System design

Dec 26, 2026 · Arye

The API, the query definitions and the benchmark stay fixed from step 0 onward, and only the write path and the storage behind them change. This covers the overall architecture lightly and step 0 in detail, following the [PRD](prd.md).

## Decisions

Four choices shape every step 0 number. Arye agreed all four on December 26, 2026.

| # | Question | Decision | Alternative not taken | Why |
| --- | --- | --- | --- | --- |
| S1 | What does one insert per event mean for a batch request? | Each event is its own transaction, inserted in turn | One transaction per request | It is the literal naive version, and each event’s result is independent. Grouping writes is step 2’s subject. |
| S2 | Does the events table have any index? | None, not even a primary key on `uuid` | `uuid` as primary key | A primary key creates an index, so step 1 would have no clean baseline. The cost: a retried event is stored twice until step 2. |
| S3 | How big is the database server? | Cap Postgres at 4 CPUs and 8 GB of memory | Give it the whole Mac | It resembles a small team’s server, and data outgrows memory at a size we can load. |
| S4 | What counts as failure? | Ingest p99 over 250 ms, or query p99 over 1 s | Other limits | The line has to be fixed before the first run. The full rule is under Benchmark. |

## Architecture

```mermaid
flowchart LR
    apps["<b>Apps</b><br/>browser SDK, servers"]
    bench["<b>Benchmark</b><br/>seeded data, known answers"]
    dash["<b>Dashboard</b><br/>built after step 5"]
    capture["<b>Capture API</b><br/>PostHog capture v1 subset<br/>a result for each event"]
    keys["<b>Projects and keys</b>"]
    query["<b>Query API</b><br/>PostHog query subset<br/>Q1 to Q4, later Q5 to Q7"]
    write["<b>Write path</b><br/>step 0: insert per event<br/>later: queue, batches"]
    store["<b>Event store</b><br/>step 0: one Postgres table<br/>later: columnar, sharded"]
    apps --> capture
    bench --> capture
    bench --> query
    dash --> query
    capture --> keys
    query --> keys
    capture --> write --> store
    query --> store
    classDef changes stroke-width:3px,stroke:#2a78d6
    class write,store changes
```

The two boxes with a thick blue border are replaced when a benchmark calls for it. The
contract of the others stays the same across steps.

Three contracts hold from step 0 to step 6, which is what makes the steps comparable:

- **The APIs:** same paths, fields and error codes. Steps may add to them but not change them.
- **Q1 to Q4:** same definitions and same correct answers, whatever stores the data.
- **The benchmark:** same seed and workloads, sent over HTTP, so it never depends on the storage.

What `ok` guarantees is the one promise that may change. Step 0 means committed to Postgres. If step 2 acknowledges from a queue instead, its write-up has to say so.

Projects and keys stay in Postgres even if events move elsewhere, because they are small and need transactions.

## How the system evolves

| Step | Adds | Pipeline (new or changed parts in bold) |
| --- | --- | --- |
| 0 and 1 | Baseline, then indexes | API → **one events table** |
| 2 | Batching and a queue | API → **queue** → **batch writer** → one events table |
| 3 | Partitions and rollups | API → queue → batch writer → **partitions, rollups** |
| 4 | Columnar storage | API → queue → batch writer → **columnar store** |
| 5 | Funnels, retention, identity | API → queue → batch writer → **adds user identity** |
| 6, v2 | Sharding and replication | API → queue → batch writer → **shards, replicas** |

Each step needs evidence from the one before it, and its technology is chosen then, not now.

| Step | Evidence that would justify it | Left open until then |
| --- | --- | --- |
| 1 Indexes | Query plans show most rows read are thrown away | Which indexes, and how much write speed they may cost |
| 2 Batching and a queue | Ingest fails the limit while the time goes on per-event overhead | Which queue, and what `ok` guarantees |
| 3 Partitions and rollups | Indexed queries still fail as history grows | Partition size, and how to roll up unique users |
| 4 Columnar storage | Wide scans fail even with partitions and rollups | ClickHouse or another store, and its sort key |
| 5 Funnels, retention, identity | Product need: Q5 to Q7 | How to merge users without rewriting history |
| 6 Sharding | One node runs out of disk, memory or write capacity | Shard key and rebalancing |

If the evidence does not appear, the step is dropped and the benchmark that ruled it out is published.

## Step 0: overview

```mermaid
flowchart LR
    subgraph docker["Docker Compose on one Mac"]
        bench["<b>Benchmark</b><br/>sends on a fixed schedule<br/>checks known answers<br/>saves raw results"]
        server["<b>Go server</b><br/>1. check the token<br/>2. validate the batch<br/>3. insert events in turn<br/>4. return each result"]
        pg["<b>Postgres 19</b><br/>one table, no indexes<br/>one commit per event<br/>4 CPUs, 8 GB (S3)<br/>data on a named volume"]
        bench -->|batch| server
        server -->|results| bench
        server -->|1 event| pg
        pg -->|committed| server
    end
```

A batch of 100 events makes 100 inserts and 100 commits, one after another on one connection. If the client disconnects partway, the events already committed stay. Queries use the same server and the same connection pool.

## Step 0: API

### Capture

`POST /i/v1/analytics/events` follows [PostHog capture v1](https://posthog.com/docs/api/capture-v1): same body, limits, error codes and per-event results. A malformed request is rejected whole; a bad event is dropped alone. It differs in four places.

| Case | Step 0 | PostHog |
| --- | --- | --- |
| Unknown token | `401` `invalid_api_token` | `200` with `ok`, and nothing is stored |
| `PostHog-*` headers | Optional and ignored | Required |
| Compressed body | `415` `unsupported_encoding` | `gzip`, `deflate`, `br` and `zstd` accepted |
| Wrong client clock | `timestamp` stored as sent | Corrected from a request header |

The first difference is deliberate: reporting `ok` for an event that was thrown away breaks the PRD’s data-loss requirement.

Each result has one meaning:

- **`ok`**: the insert committed with `synchronous_commit` on, so the event survives a Postgres crash. Surviving a power cut also depends on how Docker flushes its disk, which is not verified.
- **`drop`**: the event is invalid, or holds data Postgres can never store, such as a NUL character.
- **`retry`**: any other database error. If the connection breaks during a commit, the event may already be stored, so a retry can duplicate it.

### Query

`POST /api/projects/:project_id/query/` accepts a small part of [PostHog’s query schema](https://github.com/PostHog/posthog/blob/master/frontend/src/queries/schema/schema-general.ts), with a read key that is separate from the write token.

| Query | `kind` | Fields that define it |
| --- | --- | --- |
| Q1 Trend | `TrendsQuery` | `interval: day`, one series with `math: total` |
| Q2 Unique users | `TrendsQuery` | `interval: week`, one series with `math: dau` |
| Q3 Breakdown | `TrendsQuery` | `breakdownFilter` on `country`, limit 10, `display: ActionsBarValue` |
| Q4 User timeline | `EventsQuery` | `event_metadata` filter on `distinct_id`, newest first, limit 100 |

- An unsupported field returns `400`. Ignoring it would return a wrong number that looks right.
- Weeks start on Monday, in UTC. Q2 counts users per calendar week, not PostHog’s rolling `weekly_active`.
- A user is a `distinct_id` until step 5 adds identity merging.
- Response field names follow PostHog’s source, checked on December 26, 2026. Display-only fields such as labels are left out. Both ends of the date range are required, and Q3 must turn off PostHog’s “other” row.

## Step 0: storage

One table holds every project’s events. Properties stay in a single `jsonb` column, and nothing is indexed.

```sql
CREATE TABLE events (
    project_id  bigint      NOT NULL,
    timestamp   timestamptz NOT NULL,
    received_at timestamptz NOT NULL,
    uuid        uuid        NOT NULL,
    event       text        NOT NULL,
    distinct_id text        NOT NULL,
    properties  jsonb       NOT NULL
);
```

A small `projects` table holds names and hashed keys. The server loads it once at startup, so checking a key adds no query to the measured path.

```sql
-- Q1: events per day
SELECT date_trunc('day', timestamp, 'UTC') AS bucket, count(*)
FROM events
WHERE project_id = $1 AND event = $2 AND timestamp >= $3 AND timestamp < $4
GROUP BY bucket ORDER BY bucket;

-- Q2: active users per week, any event
SELECT date_trunc('week', timestamp, 'UTC') AS bucket, count(DISTINCT distinct_id)
FROM events
WHERE project_id = $1 AND timestamp >= $2 AND timestamp < $3
GROUP BY bucket ORDER BY bucket;

-- Q3: top 10 values of one property
SELECT coalesce(nullif(properties->>$5, ''), 'no value') AS value, count(*) AS total
FROM events
WHERE project_id = $1 AND event = $2 AND timestamp >= $3 AND timestamp < $4
GROUP BY value ORDER BY total DESC, value LIMIT 10;

-- Q4: latest events for one user
SELECT uuid, event, timestamp, properties
FROM events
WHERE project_id = $1 AND distinct_id = $2 AND timestamp > $3 AND timestamp < $4
ORDER BY timestamp DESC, uuid DESC LIMIT 100;
```

The server fills empty days with zeros, and the tie-breaks keep Q3 and Q4 repeatable. Q3 and Q4 read one row past their limit, to report whether there are more.

### Versions and settings

| Part | Choice | Reason |
| --- | --- | --- |
| Postgres | 19.0 | Current major version, [released November 19](https://www.postgresql.org/docs/19/release-19.html). Switching later would make earlier results hard to compare |
| Go | 1.27.5 | [Current stable](https://go.dev/dl/) |
| Driver | pgx 5.14.0 with its pool | Native Postgres driver, and supports the `COPY` used to load data |
| Pool size | 16, set explicitly | The default follows the machine’s CPU count, so results would shift between machines |
| Postgres settings | Defaults, plus `pg_stat_statements` and I/O timing | Tuning is a fix, so it needs a measured problem first |

## Step 0: benchmark

### Load estimate

These figures are arithmetic, not measurements. They assume 50 events per user per day and a peak of 10 times the average.

| Daily active users | Events per day | Average per second | Peak per second | Days to reach 100M events |
| --- | --- | --- | --- | --- |
| 1,000 | 50,000 | 0.6 | 6 | 2,000 |
| 10,000 | 500,000 | 6 | 58 | 200 |
| 100,000 | 5,000,000 | 58 | 579 | 20 |

Measured on December 26, 2026: 1M generated events take 302,718,976 bytes, or 302 per event. At that size, 10M events would take about 3 GB and 100M about 30 GB, against the 8 GB in S3.

### Dataset

- The same seed always gives the same events: 20 projects over 90 fixed days, with skewed project sizes, event names and user activity.
- The generator works out the answers to Q1 to Q4 as it creates events, separately from the SQL. Every benchmark run checks against them.
- Test data is loaded with `COPY`, not the API. Even at 1,000 events per second, 100M events would take almost 28 hours to send.
- After each load the table is vacuumed and analyzed, so every run starts from the same state.

### Runs

| Run | Question | Method |
| --- | --- | --- |
| A. Ingest ramp | What rate holds? | One event per request, doubling the rate every 60 s until it fails |
| B. Batch size | Does a bigger request help? | Run A again with 10 and 100 events per request |
| C. Queries | How does each query grow with data? | Q1 to Q4 alone at 1M, 10M and 100M events, with cold and warm cache |
| D. Mixed | Do reads and writes hurt each other? | Ingest at half of run A’s limit, with 1, 4 and 16 clients querying |

- **Fixed arrival rate:** the generator sends on schedule even when the server is slow, and latency counts from the scheduled time. Waiting for each reply would hide the queueing. At most 256 requests are open at once, and waiting for one of them counts too.
- **Repeats:** every run happens three times, and all three results are saved. A p99 is reported only with at least 100 samples.
- **Setup:** the server, Postgres and generator each run in a container, so reproducing it needs only Docker. The generator’s CPU use is recorded.

### Failure rule (S4)

- **Ingest fails** at the first 60 s stage where p99 passes 250 ms, over 0.1% of events are not `ok`, or throughput falls below 99% of the rate sent.
- **A query fails** at the first dataset size where its warm p99 passes 1 s. Any query is stopped at 60 s.

### Evidence to collect

- `EXPLAIN (ANALYZE, BUFFERS)` for each query at each size
- `pg_stat_statements`, `pg_stat_io`, `pg_stat_wal`, and samples of what sessions are waiting on
- CPU, memory and disk use per container, and Go profiles of the server
- Table size and bytes per event

## Step 0: observability

Prometheus and Grafana run beside the system from the first benchmark, so each load stage lines up with what the server, Postgres and the machine were doing.

```mermaid
flowchart TB
    bench["<b>Benchmark</b><br/>target rate, latency"]
    server["<b>Go server</b><br/>time spent in each stage"]
    pg["<b>Postgres</b><br/>statistics views"]
    docker["<b>Collector: Docker</b><br/>CPU, memory, disk"]
    sql["<b>Collector: SQL</b><br/>waits, commits, WAL, I/O"]
    prom["<b>Prometheus</b><br/>collects every metric on one clock"]
    graf["<b>Grafana</b><br/>one dashboard per run: load, latency, Postgres, machine"]
    bench -->|events| server -->|SQL| pg
    pg --> sql --> prom
    bench --> prom
    server --> prom
    docker --> prom --> graf
    bench -->|run and stage marks| graf
```

### How a run is correlated

1. The benchmark gives each run an ID and publishes its target rate as a metric. The load steps are then drawn on the same chart as the latency.
2. It marks the start and end of every stage in Grafana, labelled with the run ID.
3. When the run ends, it prints a dashboard link already set to that run’s time range.
4. It saves the main series as CSV beside the raw results, so a write-up’s charts outlive the Prometheus data.

### The dashboard

One dashboard on a shared time axis. The top shows the peak rate stored and the latest values of the rest, with ingest and query p99 in red when they pass the limits of 250 ms and 1 s, and a bar for each run. The rows below follow an event through the system:

| Row | Shows | Question it answers |
| --- | --- | --- |
| Load and latency | Target and achieved rate, requests, and the latency that the benchmark and the server see | When did it stop keeping up? |
| Storing events | Ingest time split into stages, batches, and the connection pool | Where does the time go? |
| Postgres | What sessions wait on, time per statement, commits, WAL, reads from cache and disk, table size | What is the database busy with? |
| ClickHouse | How far charts lag, events copied, parts and merges, rows read | Does the copy keep up, and what do queries cost? |
| Machine | CPU, CPU throttling, memory and disk for each container | Which resource ran out, and whose? |

A color means the same thing in every panel of a kind: each container and each query keeps its own. Runs are shaded in violet on every chart.

### Tools

| Part | Choice | Reason |
| --- | --- | --- |
| Metrics store | Prometheus 3.17 | Standard for Go services and has exporters for the rest |
| Dashboards | Grafana 13.4 | Dashboards are files in the repo, and it can mark run stages |
| Postgres | OpenTelemetry Collector 0.167, [SQL query receiver](https://github.com/open-telemetry/opentelemetry-collector-contrib/tree/main/receiver/sqlqueryreceiver) | Runs our own queries on the statistics views. The released `postgres_exporter` (0.21.1) does not report wait events or I/O |
| Containers | OpenTelemetry Collector, [Docker stats receiver](https://github.com/open-telemetry/opentelemetry-collector-contrib/tree/main/receiver/dockerstatsreceiver) | Reads Docker’s own API. The usual choice, cAdvisor, was [reported in November](https://github.com/google/cadvisor/issues/3643) to see no containers on Docker 29, the version on this Mac |

Both receivers are alpha, and both work on this Mac: checked on December 26, 2026 with light traffic. Logs and traces are left out: one server and one database do not need them yet.

### Keeping the measurements honest

- **Source of record:** the benchmark’s own raw latencies give the published numbers. Prometheus samples and rounds, so Grafana explains a result but does not define it.
- **Cost of watching:** monitoring is capped at 2 CPUs and 2 GB in total. Run A is repeated once with it switched off, and the write-up reports the difference.
- **Sampling:** every second for the server, benchmark and Postgres, every 5 seconds for containers. A 60 s stage gets at least 12 samples of each.
- **Optional:** it sits in a separate Compose profile, so people who install meltedfunnel don’t have to run it. The server always exposes `/metrics`.

### Memory for Docker

Docker Desktop needs about 20 GB of the Mac’s 36, and is set to that: 8 for Postgres, 2 for monitoring, and the rest for the server, the generator and headroom.

## Step 0: predictions

Arye gave these on December 26, 2026, before the first run. They are quoted as written.

| # | Question | Arye’s prediction | Measured |
| --- | --- | --- | --- |
| P1 | What single-event rate holds in run A, and what runs out first? | insert without index cost nothing, the rate depends on the server rps and the handler code IMO, load is on server mostely no? the queries will get slower as the table grows since we perform full table scan on each | 25,600 events per second held in 3 of 3 repeats. At 51,200 it failed and levelled off at 31,300 to 32,000. Requests queued for the 16 database connections, which mostly waited on the write-ahead log flush that each commit needs. Server and Postgres CPU stayed near 2.2 of 4 cores. One run without waiting for the flush held 51,200, which confirms that the flush is the limit. |
| P2 | With 100 events per request, do events per second go up, down or stay flat? | go up (assuming same RPS rate) Revised December 26, 2026, while the run was in progress: “when I saied higher i thought server batches writes too - now that i know writes one by one I think it is similar”. The original “go up” therefore applies to step 2, where the server batches writes. | Similar. With 10 and with 100 events per request, 25,600 events per second held in 3 of 3 repeats, the same as with one. When overloaded, 100 per request reached 37,300 to 38,100, about 19% more than one per request, and 10 per request 34,700 to 36,300, about 13% more. All 16 database connections were in use. |
| P3 | At 10M events, which of Q1 to Q4 is slowest, and how slow? | since we have no indecies, I think top countries because it has a nested query - all queries scan the full table similarly but top has nested query. how slow I dont know, how can I without measuring? | Weekly users, with a warm median of 1.25 to 1.30 s in 3 repeats. The other three took 0.24 to 0.30 s. All four read the whole table. Weekly users then sorts 2.8M matching rows to count distinct users, and the sort spills to disk. Top countries sorts 0.9M. |
| P4 | At what dataset size does each query first pass 1 s? | query time affected by reading the table (full scan for all) with filtering, then streaming the data back to the caller - bigger the data longer the time. so read is the same but straming is heaviest in users per week. how many i dont know depends on pg performance I need its numbers to tell | Weekly users passes 1 s between 1M (0.13 s) and 10M (1.3 s). The other three pass it between 10M (0.24 to 0.30 s) and 100M (7.5 to 9.2 s, against 18 s for weekly users). At 100M the table is 30 GB and no longer fits in Postgres’s 8 GB, so every query reads it from disk. |
| P5 | In run D, do queries slow ingest down, and through which resource? | yes if the cpu/mem of the db is loaded because scanning full table it will slow the ingest, ow not since inserting to the DB in append approach I think | Yes, through Postgres’s CPU and its connections. At 12,800 events per second on 10M events, one query client raised ingest p99 from 1 to 38 ms. Four clients cut ingest to 5,300 to 5,500 events per second, and 16 clients to 240 to 260. Postgres was at its 4-CPU cap with 4 and 16 clients, and all 16 connections were in use. |

## Step 0: repo and build order

```text
cmd/server/          HTTP server
cmd/bench/           load, verify, run
internal/capture/    request parsing, validation, per-event results
internal/query/      Q1 to Q4: parse, run, shape the response
internal/postgres/   pool, migrations, SQL
bench/step-0/        workload config, raw results
observability/       Prometheus config, Grafana dashboards
docs/steps/          one write-up per step
compose.yaml
```

There is no storage interface yet. It gets extracted at step 4, when a second store exists to shape it. The benchmark talks to the server over HTTP, so it carries over unchanged.

1. **Capture:** Compose file, schema and ingest. Done when a `curl` event lands in the table and each error case returns its documented code. Metrics are built in from here.
2. **Queries:** Q1 to Q4. Done when hand-written fixtures return the right answers.
3. **Generator:** seeded data and known answers. Done when two runs give identical data and 1M events pass the correctness check.
4. **Harness:** runs A to D from one command, with the monitoring stack and dashboard. Done when raw results are saved with hardware, configuration and commit, and a run’s link opens its dashboard.
5. **Break it:** record predictions, run, diagnose and write up. Done when the step is tagged.

Left out of step 0: indexes, deduplication across requests, compression, key management, the CLI and the dashboard. `curl` examples stand in for the CLI.
