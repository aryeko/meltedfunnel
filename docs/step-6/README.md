# Step 6: copies and shards

A second ClickHouse server can now hold a copy of all events, so that losing one server loses neither history
nor charts. Shards, where each server holds a part of the events, were tried by hand and **not built**: they
were no faster than one server with the same hardware. Why copies came first is in the [design](design.md).

**Results:**

- **Losing a server:** at 12,800 events per second with 16 clients querying, each server was killed once for
  30 seconds, in two runs. No event was lost or doubled, no query failed, and charts were at most 10.6 seconds
  behind.
- **At 300M events, one server missed the 1 s limit** for the funnel, weekly users and retention, even alone.
  Twice the hardware saved only the funnel, in one server or in two shards.
- **Less work beat more servers:** a small table with one row for each ID and week now answers weekly users in
  0.28 s and retention in 0.61 s, on one server. Keeping it up to date costs almost nothing.
- **Still over 1 s at 300M events:** the funnel (1.25 s), and both weekly charts when four people ask at once.

## Setup

The Mac, data (seed 1) and pass rules are those of [step 0](../step-0/README.md#setup). Several servers have
to share Docker's 18 CPUs and 26 GB, so Postgres and the load client get less than in step 5, and all layouts
were measured with the same [limits](limits.yaml). **Do not compare these numbers with earlier steps
directly.**

| Layout | ClickHouse |
|---|---|
| One node | 4 CPUs, 8 GB |
| [Bigger node](bigger-node.yaml) | 8 CPUs, 16 GB |
| [Two copies](../../compose.copies.yaml) | 2 × 4 CPUs and 8 GB, all events on both, and three small Keepers |
| [Two shards](two-shards/) | 2 × 4 CPUs and 8 GB, half of the events on each |

All events come with logins, so that three in ten IDs belong to another ID's person, except in the runs with
reads and writes together. At 300M events they are written straight into ClickHouse, the load client gets 5 GB
and Postgres 1 GB. **Every result is one run unless marked.** All servers share one disk and no real network
lies between them.

## Losing a server

These runs are from before the small table. [With it](#while-events-arrive), a server was killed again.

10M events, then 12,800 new ones per second for 3 minutes while 16 clients ask the four questions of earlier
steps.

| | One node | Two copies | Two copies, each killed once |
|---|---|---|---|
| Events lost or doubled, of 4.6M | 0 | 0 | 0 |
| Failed queries | 0 | 0 | 0 |
| Queries answered | 10,242 | 20,747 | 16,735 |
| Slowest p99 of a query | 511 ms | 258 ms | 493 ms |
| Ingest p99, limit 250 ms | **468 ms** | 37 ms | **435 ms** |
| Charts behind, at most | 2.5 s | 1.3 s | 10.6 s |

**How long charts stand still** depends on how the server goes. After the first kill, the batch in flight
waited 5 seconds for a copy that no longer came, then the worker waited 5 more before it tried again. After
the second, the connection broke at once, and charts were 6.0 seconds behind.

**The high ingest p99 says nothing about copies.** Six runs with 16 clients gave a p99 from 10 to 468 ms, with
and without copies or failures. [Why it varies](#why-ingest-stalls-now-and-then) lies below the databases.

```bash
export COMPOSE_FILE=compose.yaml:compose.copies.yaml:docs/step-6/limits.yaml BENCH_CPUS=2 EVENTS=10000000 REPEATS=1 RATE=12800
bench/run.sh failover
CLIENTS=16 STAGE=180s REPLACE=1 bench/run.sh mixed # then on empty volumes without compose.copies.yaml
```

A server that loses its disk was tested with fewer events in a cloud container: an empty server under the same
name was filled from the other one while events kept coming, and none was missing.

## Why ingest stalls now and then

The same test on one node, with samples of Postgres and the disk every second. All three have the same load.

| | Ingest p99, 16 clients | Seconds of 180 with a p99 over 100 ms |
|---|---|---|
| Postgres with 2.5 GB | 12 ms | 2 |
| Postgres with 8 GB | 221 ms | 9 |
| Postgres with 2.5 GB, repeated | 10 ms | 0 |

**A few pauses decide the result.** In 3 minutes, 1% of the requests is less than 2 seconds' worth. In each
pause that was sampled, one process waited for the log to reach the disk, and the others waited for that
process.

**In the one pause that could be followed further down, the Mac's disk was busy with something else.**
Docker's disk finished nothing for 240 ms. A small write outside Docker took 116 ms instead of 0.1. The Mac
wrote about ten times as much as usual, and most of that did not come from Docker.

Postgres's CPU limit and merges in ClickHouse are not the cause, and more memory did not prevent the pauses.
Only one of the 12 slow seconds had a checkpoint. **Still open:** whether the other pauses have the same
source, and why there are more of them while clients query.

## Do copies make queries faster?

Four clients that ask for the same funnel at 100M events. Median / p99.

| Funnel | One node | Bigger node | Two copies |
|---|---|---|---|
| 3 steps | 1.51 / **1.90 s** | 0.80 / **1.04 s** | 0.60 / 0.82 s |
| 2 events in turns, 5 steps | 4.90 s | 2.53 / **3.31 s** | 2.30 / **3.26 s** |
| 5 most common events | 3.02 / **3.60 s** | 1.59 / **1.97 s** | 1.30 / **1.61 s** |
| 10 most common events | 5.40 s | 2.92 / **3.59 s** | 2.29 / **3.18 s** |

Without a p99, there were too few answers for one. **Two copies do what twice the hardware does,** because
queries take turns between them. The small gap between them and the bigger node is one run each, so it proves
nothing. CPU is the limit in every layout.

**One person looking alone gains nothing from a second copy:** one query runs on one server. The bigger node
speeds that up as well.

So copies are for surviving a failure. For speed alone, a bigger server is simpler.

```bash
export BENCH_CPUS=2 EVENTS=100000000 LOGINS=1 DIRECT=1 REPEATS=1 COLD=
bench/run.sh queries
KEEP=1 CLIENTS=4 QUERIES=funnel,funnel_again,funnel_5,funnel_10 bench/run.sh queries
```

## 300M events: does one server fail?

One client, up to 100 warm runs per query. Median / p99, or the median alone where fewer than 100 answers came
back.

| Query | One node | Bigger node |
|---|---|---|
| Events per day | 54 / 70 ms | 32 / 39 ms |
| Top countries | 133 / 141 ms | 74 / 80 ms |
| Top browsers | 245 / 258 ms | 131 / 152 ms |
| Latest events of a person | 27 / 32 ms | 18 / 21 ms |
| Funnel, 3 steps | 1.12 / **1.18 s** | 0.73 / 0.76 s |
| Active users per week | **1.61 s** | 0.93 / **1.08 s** |
| Retention, 13 weeks | **2.59 s** | **1.95 s** |

**Yes, for three of seven queries.** By the rule set in the design, that called for shards. Four funnels at
once miss 1 s by far in both layouts, with medians of 6.4 to 18.6 s and 4.1 to 11.7 s.

The events take 24.8 GB, and loading them took 16 minutes. The one node used up to 7.8 of its 8 GB.

## Two shards, by hand

Before writing any code, [a trial](two-shards/) split the same events by a hash of project and ID, with
ClickHouse's `Distributed` tables. The Go server did not know about it. All 1,020 answers were right, but only
after the memory limit for a query was raised: at the default 1,500 MB, the server that puts the answers
together refused two long funnels. So these runs use 3,000 MB, on both layouts. Medians for one client:

| Query | One node, 8 CPUs | Two shards, 2 × 4 CPUs |
|---|---|---|
| Events per day | 32 ms | 38 ms |
| Top countries | 74 ms | **1.04 s** |
| Top browsers | 133 ms | **1.05 s** |
| Latest events of a person | 18 ms | 22 ms |
| Funnel, 3 steps | 485 ms | 743 ms |
| Active users per week | 1.00 s | **1.25 s** |
| Retention, 13 weeks | **1.60 s** | **1.68 s** |

- **No query gains.** Two shards bring no more CPU than one bigger server, and add the work of putting parts
  together.
- **Top countries and browsers** are far slower because each shard reads all properties. One node reads only
  the file of the one that is asked for. Asking each shard for that file directly may fix it, but was not
  tried.
- **Four funnels at once make one server the bottleneck.** It merges everything and is full, while the other
  one is half idle. 18 of the long funnels ran out of memory. Taking turns at merging was not tried.

Shards would still be the way to go past what one machine can hold. Nothing here is close to that.

**More memory makes funnels faster:** with 3,000 MB instead of 1,500, the median fell from 725 to 485 ms on
the bigger node, because nothing was written to disk on the way.

## Less work instead of more servers

Weekly users and retention only ask who was there in which week. But they read every event, and an ID has
about ten in a week. The table [`activity`](../../internal/clickhouse/activity.sql) has one row for each ID and
week, with the days and the names of the events. A [trial by hand](activity/) came first, then it was built:

- **New events:** ClickHouse adds each batch to it with a materialized view. Adding a batch twice changes
  nothing, so a batch that was cut off is simply repeated.
- **Older events:** the server adds them in the background, month by month. Charts read the events until that is
  done.
- **Two copies:** each server has the view, and ClickHouse copies the rows.

### One question at a time

One node with 4 CPUs, 100 warm runs. Median / p99, or the median alone where fewer than 100 answers came back.

| | From events | From the small table |
|---|---|---|
| Active users per week, 300M | **1.61 s** | 0.28 / 0.33 s |
| Retention, 300M | **2.59 s** | 0.61 / 0.70 s |
| Active users per week, 100M | 417 / 488 ms | 65 / 178 ms |
| Retention, 100M | 569 / 636 ms | 131 / 282 ms |

At 300M events it has 31.4M rows and takes 670 MB, 2.7% of the events' size. Filling it took 49 s, and 17 s at
100M, with nothing else going on. It was compared with the events for every ID and week, and no row was wrong.

### Four people at once

| | 100M | 300M |
|---|---|---|
| Active users per week | 0.39 / 0.60 s | 1.70 / **2.73 s** |
| Retention | 0.89 / **1.19 s** | 4.27 / **5.40 s** |

**This still misses the limit,** and the CPU is full. At 300M events, each query also costs more CPU than alone,
which is not explained yet. The dashboard's cache helps when people open the same board.

### While events arrive

10M events, then 12,800 new ones per second: 3 minutes alone, and 3 minutes with 16 clients that ask five
questions, retention among them. Two runs each, taking turns.

| | Without the table | With it |
|---|---|---|
| Events lost or doubled, of 4.6M | 0 / 0 | 0 / 0 |
| Copying a batch to ClickHouse, without queries, median | 50 / 48 ms | 59 / 59 ms |
| ClickHouse's CPU, without queries | 0.21 / 0.20 | 0.21 / 0.21 |
| Ingest p99, 16 clients | 10.8 / 9.3 ms | 9.4 / 8.7 ms |
| Queries answered | 5,959 / 6,034 | **18,434 / 18,612** |
| Active users per week, p99 | 779 / 788 ms | 201 / 202 ms |
| Retention, p99 | 886 / 886 ms | 265 / 265 ms |

**The table costs about 10 ms per batch, and three times as many queries get an answer.** The other three
questions do not use it, but got faster too, probably because the weekly ones leave them more CPU.

With two copies, each killed once for 30 seconds under the same load, again nothing was lost, doubled or
refused. Charts were at most 2.1 s behind, and the table was right on both servers. That is one run, so it does
not show that the 10.6 s from before are gone.

**What still reads the events:** funnels, and charts with a filter on a property.

```bash
export COMPOSE_FILE=compose.yaml:docs/step-6/limits.yaml BENCH_CPUS=2 REPEATS=1 RATE=12800 STAGE=180s CLIENTS=16
EVENTS=10000000 QUERIES=trend,unique_users,breakdown,timeline,retention bench/run.sh mixed
```

## What was decided

| Rule from the design | Measured | |
|---|---|---|
| Copies stay if a lost server loses and doubles nothing | 0 of 4.6M events | Holds |
| ... queries work again within 10 s | None failed | Holds |
| ... ingest p99 stays within 250 ms | 435 ms with two failures, 37 ms without, 10 to 468 ms on one node | Not clear |
| Four funnels at once at 100M pass 1 s | 3 steps: 0.82 s. Longer ones: up to 3.3 s | Only the shortest |
| Shards stay if they pass where one node fails at 300M | Weekly users and retention still fail | **Dropped**, for a small table |

Arye chose to skip the predictions for this step.

## Known problems

- **Postgres is still a single server.** While it is down, no new events are accepted.
- **Copies on one machine** protect against a lost container or volume, not a lost machine.
- **Going back to one server** has no tool.
- **Memory at 300M events is tight.** One node used up to 7.8 of its 8 GB, and once also at 100M for a few
  seconds, which no query explains.
- **Not measured:** a real network between servers, separate disks, replacing a server at 100M events or more,
  stopping a Keeper under load, and logins while a server is lost.

## Raw results

[reports/](reports/) has the `report.json` of every run above, named by start time in UTC. The runs at 10M are
from commit `3338b3f`, the others from `d1df123`, and the shards and runs with 3,000 MB from `adb2c37`, and
those looking for the pauses from `374409e`. The queries and tables are the same in all of them. The trial of
the small table is in `activity-one-node.txt` and `activity-bigger-node.txt`. The runs with the table that was built are from
`5ea2866`, and those without it next to them from `0a7661a`.

| Runs | Reports |
|---|---|
| 10M, two copies, queries alone | `095608` |
| 10M, two copies with each server killed once, two copies, one node | `095759`, `100736`, `101524` |
| 10M, one node, looking for the pauses | `160616`, `161412`, `162303` |
| 100M, one node, one and four clients | `123236`, `123651` |
| 100M, bigger node | `124450`, `124813` |
| 100M, two copies. Other work on the Mac disturbed the first, so it was repeated | `130051`, `142504`, `130530` |
| 300M, one node | `133653`, `134925` |
| 300M, bigger node, and with 3,000 MB per query | `140325`, `141406`, `153455` |
| 300M, two shards | `150409`, `152115` |
| Small table, 300M, one and four clients | `062639`, `084135` |
| Small table, 100M, one and four clients | `084656`, `085038` |
| 10M with the small table, and without | `075104`, `080932`, and `080021`, `081848` |
| 10M, two copies with the small table, each killed once | `082814` |
| Small table, disturbed by other work on the Mac and repeated | `063635`, `064648`, `065126`, `065501`, `072419`, `073326` |

`activity-fill-*.txt` has the time for each month, and `activity-check-10m.txt` the comparison with the events.
