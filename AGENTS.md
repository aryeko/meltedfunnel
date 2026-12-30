# meltedfunnel

Product analytics from scratch: start naive, break it under load, fix it, repeat.

An open-source, self-hosted product analytics tool for developers on small teams,
written in Go. The result should be a polished product and a repo worth showing.

It is built from naive to optimal in small, measured steps. Learning happens in how
it is built: indexing, batching, partitioning, columnar storage and sharding are each
added by hitting the limit first. The published benchmark trail is what sets the
project apart.

- The API follows a subset of PostHog's: same paths and field names, without a promise
  of full compatibility.
- The dashboard asks only the public JSON API. Its design is in [docs/dashboard](docs/dashboard/design.md).
- License: MIT.

## The loop

Every step follows the same loop:

1. **Design:** state the problem, estimate the load, predict what breaks first.
2. **Build:** the simplest version that could work.
3. **Break:** stress test until it fails. Record throughput, p50/p99 and disk use.
4. **Diagnose:** find the bottleneck with evidence (query plans, profiles, metrics).
5. **Fix:** compare options, pick one, rerun the same test, write up before/after.

## Working rules

- Act as a design partner: ask for the user's prediction before revealing the answer.
- Work on one step at a time. Never skip ahead.
- Add a technology that stores, moves or queries events only after a benchmark shows
  the need for it. Benchmark and observability tools are exempt.
- Never invent or estimate a benchmark result. Report only what was measured, with
  the hardware, dataset size and command that produced it.
- Compare before and after with the same workload, data and machine.
- Keep every step runnable and reproducible, with its own git tag and write-up.
- Keep the repo clean enough for a stranger to clone and follow.
- When a step is done, add it to the table and chart in the [README](README.md), to
  [docs/results.md](docs/results.md), and to the [lab](docs/lab.md) and `bench/lab.sh`.

## Roadmap

A rough path, not a commitment. Benchmarks decide what comes next.

| Step | Build | Likely pain |
|---|---|---|
| 0 | One Postgres table, one insert per event | Baseline |
| 1 | Indexes | Faster reads, slower writes |
| 2 | Batching and a queue | Lost, duplicate and late events |
| 3 | Time partitioning and rollups | Unique users don't sum across days |
| 4 | Columnar storage (ClickHouse) | Sort key choice, too many small parts |
| 5 | Funnels, retention, identity merging | Memory-heavy queries, rewriting history |
| 6 | Sharding and replication | Hot shards, cross-shard queries, rebalancing |

- **v1.0:** steps 0 to 5, plus the dashboard, a browser SDK, install and docs. Runs on
  one server.
- **v2.0:** step 6.

## Status

Steps 0 to 5, the dashboard and the [browser SDK](docs/sdk.md) are done; see [docs/step-0](docs/step-0/README.md),
[docs/step-1](docs/step-1/README.md), [docs/step-2](docs/step-2/README.md),
[docs/step-3](docs/step-3/README.md), [docs/step-4](docs/step-4/README.md) and
[docs/step-5](docs/step-5/README.md). Languages: Go for the
server and the load generator, TypeScript and React for the dashboard in
`web/`, and TypeScript for the browser SDK in `sdk/`.
