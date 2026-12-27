# Product requirements

Dec 26, 2026 · Arye · Version 1, approved December 26, 2026

## Summary

meltedfunnel is an open-source, self-hosted product analytics tool written in Go. A small team runs it on its own server, sends events, and sees trends, unique users, breakdowns, funnels and retention in a dashboard. It is built in measured steps: it starts as one Postgres table and changes only when a benchmark shows it has to. That record is published with the code and is what sets the project apart.

Items marked **(A)** are working assumptions. They were not confirmed one by one, so system design can revisit them.

```mermaid
flowchart LR
    app["<b>Your app</b><br/>HTTP API from step 0<br/>Browser SDK from v1.0"]
    subgraph install["meltedfunnel, on your own server"]
        ingest["<b>Ingest API</b><br/>Accepts events over HTTP<br/>Follows PostHog's event format"]
        store["<b>Event store</b><br/>Starts as one Postgres table<br/>Changes when a benchmark fails it"]
        query["<b>Query API</b><br/>Trends, uniques, breakdowns, timeline<br/>Funnels and retention from step 5"]
    end
    dash["<b>Dashboard</b><br/>For the whole team<br/>From v1.0"]
    cli["<b>CLI and JSON</b><br/>For developers<br/>From step 0"]
    app --> ingest --> store --> query
    query --> dash
    query --> cli
```

## Decisions

| # | Question | Answer | State |
| --- | --- | --- | --- |
| D1 | Product or learning project? | A product. Learning happens in how it is built; the result is a polished open-source repo. | Decided |
| D2 | Is there a UI? | Yes, but not in the early steps. | Decided |
| D3 | Where does it run? | On the builder’s Mac for now; a real deployment is tested later if needed. | Decided |
| D4 | What is in v1.0? | Steps 0 to 5 plus the dashboard. Sharding follows as v2. | Decided |
| D5 | Who is it for? | Developers on small teams who want to self-host. | Decided |
| D6 | Which license? | MIT, for the fewest barriers to use. | Decided |
| D7 | One project or many per install? | Many: every event carries a `project_id` from step 0. | Working assumption (A) |
| D8 | How large does test data get? | 1M, 10M and 100M events, with 1B as a stretch. | Working assumption (A) |
| D9 | Do we design our own API? | No. Follow an existing one: a subset of PostHog’s current API, with the same paths and field names. | Decided; PostHog as the model (A) |
| D10 | When does observability arrive? | Step 0, with load and system behavior visible together for every benchmark run. | Decided |

## Problem

A small team that wants to own its analytics data needs a tool it can install, run and understand without a data engineer. It also needs to know how far that tool will go on its hardware before it struggles.

Most material on scaling analytics has the opposite gap: it shows a queue, a columnar store and shards, but not the measurement that made each one necessary. meltedfunnel publishes both the tool and those measurements.

## Goals

1. Ship a self-hosted analytics tool that a developer can install and get a first chart from in minutes.
2. Answer real product analytics questions correctly at every step.
3. Back every performance claim with a benchmark that a stranger can rerun from a git tag.
4. Present it as a repo worth showing: clear README, clean code, good docs, a dashboard that looks finished.
5. Learn indexing, batching, partitioning, columnar storage and sharding by reaching each limit before fixing it.

## How it is built

Every step goes through the same loop, and the fix is judged by the test that broke the previous version.

```mermaid
flowchart LR
    design["<b>1. Design</b><br/>State the problem, estimate<br/>load, predict what breaks"]
    build["<b>2. Build</b><br/>The simplest version<br/>that could work"]
    break["<b>3. Break</b><br/>Stress test until it fails<br/>and record the numbers"]
    diagnose["<b>4. Diagnose</b><br/>Find the bottleneck<br/>with evidence"]
    fix["<b>5. Fix</b><br/>Compare options, pick one,<br/>measure before and after"]
    done["<b>Step is done</b><br/>Git tag, raw results<br/>and a write-up"]
    design --> build --> break --> diagnose --> fix --> done
    fix -->|rerun the same test| break
    done -->|next step| design
```

## Non-goals (A)

- Matching Mixpanel or PostHog feature for feature, or promising full compatibility with their APIs
- Session replay, feature flags, experiments, surveys and autocapture
- A hosted service, billing, or organizations with roles
- Client SDKs beyond one for the browser; servers use the HTTP API
- A support commitment or uptime promise

## Users

The self-hosting developer decides whether the product gets adopted, so installation and correctness come before extra features. The build order still follows the benchmarks.

| User | Job | What they need |
| --- | --- | --- |
| Developer on a small team (primary) | Add analytics to an app without sending data to a vendor | Quick install, simple event API, safe retries, easy upgrades and backups |
| Product manager or founder on that team | Ask “how many, who, where do they drop off, do they return?” | Correct answers at interactive speed, in a dashboard with no SQL |
| Engineer visiting the repo | Judge the work, learn from it, rerun it | A strong README, readable code, a write-up and raw results per step |
| Arye, builder and maintainer | Learn scaling by predicting, breaking and fixing | A fast test loop and one variable changed at a time |

Until v1.0 the load generator stands in for the first two: it sends events as the app would and asks the questions a product manager would.

## Features

### Ingest

- The API follows [PostHog capture v1](https://posthog.com/docs/api/capture-v1): `POST /i/v1/analytics/events` with the project token in the `Authorization` header.
- The body has `created_at` and a `batch` of events. Each event has `event`, `uuid`, `distinct_id`, `timestamp` and free-form JSON `properties`. The server adds the project, from the token, and `received_at`.
- The response gives a result for each event, keyed by its `uuid`, so a client retries only what failed.
- `uuid` is client-generated and required from step 0. Deduplication across requests is not promised until step 2, when retries make duplicates measurable.
- A success response states what is guaranteed at that step. Any change to that guarantee, such as acknowledging before the write is durable, is called out in the write-up.
- PostHog-only parts, such as AI events, session and window IDs and its SDK headers, are accepted and ignored **(A)**.

### Queries

Queries follow [PostHog’s query API](https://posthog.com/docs/api/queries): `POST /api/projects/:project_id/query/` with a typed query. Q1 to Q3 map to `TrendsQuery`, Q4 to `EventsQuery`, Q5 to `FunnelsQuery` and Q6 to `RetentionQuery`. Q7 relies on PostHog’s `$identify` and `$create_alias` events. Raw SQL queries are out of scope **(A)**.

Reading needs a separate key from the write token. All queries take a time range and bucket days in UTC **(A)**.

| ID | Query | Example question | Available from |
| --- | --- | --- | --- |
| Q1 | Trend | Signups per day over 30 days | Step 0 |
| Q2 | Unique users | Weekly active users | Step 0 |
| Q3 | Breakdown | Signups by country, top 10 | Step 0 |
| Q4 | User timeline | Latest 100 events for one user | Step 0 |
| Q5 | Funnel | Visit → signup → purchase within 7 days | Step 5 |
| Q6 | Retention | Share of a signup cohort returning each week | Step 5 |
| Q7 | Identity merge | Join anonymous activity to a known user, including past events | Step 5 |

Q1 to Q4 stay fixed from step 0 to step 6 so that results are comparable across the whole project.

### Benchmark harness

- A seeded Go generator produces the same dataset and query mix on every run, with uneven project sizes and event popularity.
- The generator can add duplicates, late events and retries.
- One command per step loads the data, runs the test and saves raw results with hardware, dataset size, configuration and commit.
- A correctness check compares every query with a known answer for the same seed.

### Observability, from step 0

Anyone looking at a benchmark run can see what the load was doing and what the system was doing at the same moment.

- **One time axis:** request rate, latency and errors from the load generator sit alongside server, database, CPU, memory and disk metrics.
- **Marked runs:** each run has an ID with its start and end marked, so any chart can be tied to its saved results.
- **Query cost:** database time is visible for each kind of query, not only in total.
- **Reproducible views:** dashboards are stored in the repo and start with the benchmark setup.
- **Known overhead:** monitoring shares the machine with the test, so its cost is measured and reported.

These dashboards show how meltedfunnel itself performs. They are separate from the v1.0 product dashboard. The tools and setup are covered in the [system design](system-design.md).

### Dashboard, for v1.0

- Charts for Q1 to Q3, a user timeline, a funnel builder and a retention grid.
- Filter by date range and event property; save a chart and group charts on a dashboard.
- Uses the same public query API as everyone else.
- Before it exists, queries go through the JSON API and a small CLI **(A)**.

![Sketch of the v1.0 dashboard: a trend, a breakdown, a funnel and a retention grid on one screen](images/dashboard-sketch.svg)

The sketch shows content, not visual design, which starts after step 5.

### Running it, for v1.0 (A)

- Install with one Docker Compose command, with optional demo data.
- One admin login; create projects, and issue or revoke write keys.
- A small browser SDK that batches and retries.
- Versioned releases with automatic schema migrations and a documented backup and restore.
- Delete one user’s data on request, and set how long events are kept.

### The repo

- README with a dashboard screenshot, a quickstart, an architecture diagram and headline benchmark results.
- `main` always holds the current best version; each step stays available as a git tag with its write-up.
- Tests and linting in CI, an MIT license, a contributing guide and release notes.

## Scope by step

The order is a plan, not a commitment: a step’s technology is adopted only if the previous step’s benchmark calls for it.

```mermaid
flowchart TB
    subgraph steps["Steps 0 to 5: API and CLI, one git tag each"]
        direction LR
        s0["<b>0. Baseline</b><br/>One Postgres table"]
        s1["<b>1. Indexes</b><br/>Read and write trade-off"]
        s2["<b>2. Batching, queue</b><br/>Deduplicated events"]
        s3["<b>3. Partitions, rollups</b><br/>Data retention by age"]
        s4["<b>4. Columnar storage</b><br/>Larger data sizes"]
        s5["<b>5. Product queries</b><br/>Funnels, retention, identity"]
        s0 --> s1 --> s2 --> s3 --> s4 --> s5
    end
    v1["<b>v1.0: a self-hosted product for small teams</b><br/>Adds the dashboard, browser SDK, install, upgrades and docs<br/>Runs on one server"]
    v2["<b>v2.0: step 6, sharding and replication</b><br/>Grows past one server and survives losing one"]
    steps --> v1 --> v2
```

| Step | Focus | What the user gains |
| --- | --- | --- |
| 0 | One Postgres table, one insert per event | Ingest, Q1 to Q4, the harness, observability and a baseline |
| 1 | Indexes | Same features, measured read and write trade-off |
| 2 | Batching and a queue | Batched writes, stated delivery guarantee, deduplication |
| 3 | Time partitioning and rollups | Data retention by age, precomputed trends |
| 4 | Columnar storage (ClickHouse is the candidate) | Same features at larger data sizes |
| 5 | Funnels, retention, identity | Q5 to Q7 |
| 6 | Sharding and replication | Growth past one node, survival of a node loss |

### Why v1.0 comes before sharding

All seven queries exist after step 5, so the dashboard is designed once. Small teams can run v1.0 on one server without sharding.

## Quality requirements

| Area | Requirement |
| --- | --- |
| Correctness | Q1 to Q7 match the known answer for the seed. An approximate result is allowed only with a stated error bound. |
| Data loss | Every acknowledged event is accounted for after a run: stored, deduplicated or listed as lost. |
| Measurement | Report throughput, p50, p99 and disk use. Before and after runs share workload, data and machine. |
| Setup | Running it needs only Docker; developing it also needs Go. No step requires a cloud account **(A)**. |
| Dependencies | A new component that stores, moves or queries events needs a benchmark that shows the current design failing. Benchmark and observability tools are exempt. |
| Security, by v1.0 | Keys and passwords are stored hashed, write keys cannot read data, and projects cannot see each other’s events. |

This document sets no latency or throughput targets. Each step’s design states its load estimate, a prediction and the threshold that counts as failure before the test runs.

## Reference machine and data sizes (A)

The reference machine is an Apple M5 Max with 18 cores, 36 GB of memory and 237 GB of free disk on December 26, 2026.

- The largest routine dataset should exceed memory on disk; otherwise the test measures RAM. Step 0 records bytes per event to confirm that 100M is enough.
- 1B events would leave at most 237 bytes per event on this disk, indexes included. It is a stretch goal, to revisit after step 4.
- The load generator and database share the machine, so each write-up reports generator CPU use too.
- Containers on this Mac can show uneven shards, rebalancing and failover. Showing that added machines add capacity needs a real deployment.

## Success criteria

**A step is done when** it has a git tag, a one-command benchmark, saved raw results, passing correctness checks and a write-up covering prediction, failure, evidence, fix and before/after.

**The project is done when:**

- v1.0 is released, and someone else has installed it and seen their own events in a chart using only the README.
- Someone else has reproduced at least one benchmark step.
- Every roadmap step is complete, or dropped with a benchmark that shows it was not needed.
- One page compares Q1 to Q4 and ingest across all steps.

## Risks

| Risk | Response |
| --- | --- |
| Product features crowd out scaling work | The v1.0 feature list is the ceiling, and dashboard work starts after step 5 |
| Docker on macOS distorts disk and network results | Record the setup, compare only like with like, make no absolute claims |
| Synthetic data is too uniform to show real problems | Uneven project, user and event distributions from step 0 |
| Steps grow until none ship | One limit and one fix per step; anything else goes to a later step |

## Smaller open questions

- Do write-ups live only in the repo, or also on a blog? The repo only is assumed **(A)**.
- What is the dashboard built with? Left open until its design starts.
