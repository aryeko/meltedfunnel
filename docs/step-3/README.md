# Step 3: rollups and time partitions

Queries no longer count raw events when a total will do. Two small tables are updated in the
transaction that stores the events:

- `daily_counts`: events per project, event name, day and country
- `weekly_users`: one row per project, week and user

The events table is split into one partition per week, which makes an index on each user's
events affordable. At most four queries run at once; the others wait.

**Result, at 10M events:** with 16 clients running queries, ingest now holds **12,800 events
per second**. Before it stored 576. The slowest of the four queries went from about 300 ms to
15 ms. At 100M events, three of the four took 1.9 to 8.7 s before; now all take under 0.2 s.

**The price:** without queries, ingest holds **25,600 events per second instead of 51,200**,
and one of three runs just missed even that.

No single change was enough:

| Change | What it fixed | What it did not |
|---|---|---|
| Rollups | Three of four queries take 0.4 to 12 ms | 16 clients still starved ingest: 2,171/s |
| An index on each user's events | The fourth query takes 0.5 ms | Without partitions it broke ingest at 6,400/s |
| Weekly partitions | Ingest holds 25,600/s with that index | 16 clients still cut ingest to 5,646/s |
| At most 4 queries at once | Ingest holds 12,800/s with 16 clients | At 51,200/s, 4 clients still cut ingest to a third |

## Setup

The machine, containers, data and pass rules are those of [step 2](../step-2/README.md#setup),
with the load client on 8 CPUs. All runs start from 10M events and use 256 connections, one
event per request and 4 writers.

"Before" is step 2. **Every result is one run unless marked.** Only the final version was
repeated, twice.

## Queries

One client, median of 100 warm runs. "Before" is from
[step 1](../step-1/README.md#reads), which has the same two indexes.

| Query | Before | Rollups | Final |
|---|---|---|---|
| Events per day | 159 to 160 ms | 0.4 ms | 0.4 ms |
| Active users per week | 180 to 181 ms | 12 ms | 15 ms |
| Top countries | 301 to 302 ms | 0.4 ms | 0.4 ms |
| One user's latest events | 148 to 149 ms | 145 ms | 0.5 ms |

"Final" here has rollups, partitions and the user index. With empty caches the final version
took 4 to 90 ms, one sample per query.

```bash
git checkout step-3-bench-rollups
make bench RUN=queries EVENTS=10000000 INDEXES= REPLACE=1
git checkout step-3-bench-partitions
make bench RUN=queries EVENTS=10000000 INDEXES=timeline REPLACE=1
```

Partitions do not speed up these queries. All of them cover 90 days, so no week can be
skipped.

**Only `country` is counted in advance.** A breakdown by any other property still reads the
events.

### At 100M events

The table is now 30 GB, and Postgres has 8 GB of memory. One client, one run per version.

| Query | Before, warm median | Final, warm median | Before, empty caches | Final, empty caches |
|---|---|---|---|---|
| Events per day | **1.9 s, fails** | 0.4 ms | 14 s | 6 ms |
| Active users per week | **2.0 s, fails** | 149 ms | 33 s | 768 ms |
| Top countries | **8.7 s, fails** | 0.4 ms | 11 s | 7 ms |
| One user's latest events | 385 ms | 0.5 ms | 27 s | 20 ms |

Medians come from 100 runs, except the three that fail: those have 15 to 64. Empty caches
are one sample per query.

```bash
git checkout step-3-bench-final
make bench RUN=queries EVENTS=100000000 INDEXES=timeline REPEATS=1 REPLACE=1
git checkout step-3-bench-before # check the VACUUM, see below
make bench RUN=queries EVENTS=100000000 INDEXES= REPEATS=1 REPLACE=1
```

**The first "before" run was wrong and is not used.** After that load, `VACUUM` had not marked
a single page as visible to everyone. Postgres then could not answer from an index alone and
scanned the whole table: events per day took 9.0 s and weekly users 19.4 s. The numbers above
are from the same loaded table after a second `VACUUM`. The likely cause is a monitoring query
that waited for the load and still held an old snapshot. To check a load, `relallvisible`
should be close to `relpages` in `pg_class`. The [first run's reports](100m/first-run/) are
kept.

**A breakdown without totals is still slow.** Top browsers of one event, for the busiest
project, counts 9M events. It is not an API query here, but [plain SQL](100m/browsers.sql):

| | 100M events, 7 runs |
|---|---|
| Before | [8.7 to 10.9 s](100m/browsers-before.txt) |
| Final | [7.2 to 7.7 s](100m/browsers-final.txt) |

Both read the whole table, because the browser is inside `properties`.

## Writes

A ramp from 6,400 events per second, doubling every 60 seconds.

| | Held | Next rate |
|---|---|---|
| Before | 51,200/s (2 of 2) | 102,400/s: stored 84,600/s |
| Rollups | 25,600/s | 51,200/s: all stored, p99 253 ms (the limit is 250) |
| Rollups and the user index | **Nothing** | 6,400/s: all stored, p99 395 ms |
| Rollups, the user index and partitions | 25,600/s | 51,200/s: stored 50,904/s, p99 655 ms |
| Final, run 1 | 12,800/s | 25,600/s: 0.2% not sent in time (the limit is 0.1%) |
| Final, run 2 | 25,600/s | 51,200/s: stored 50,952/s, p99 540 ms |

The last three rows differ only in the query limit, which does nothing without queries. So
the final version held 25,600/s in two of three runs.

```bash
git checkout step-3-bench-final # or step-3-bench-rollups, step-3-bench-partitions
make bench RUN=ingest EVENTS=10000000 INDEXES=timeline START=6400 BENCH_CPUS=8 BATCH_WAIT=0s REPLACE=1
```

**What rollups cost.** At 51,200/s, storing one batch of about 21 events took 0.48 ms for the
events, 0.18 ms for the weekly users, 0.44 ms for the daily counts and 0.39 ms to commit.

**Writers do wait for each other.** At 51,200/s, on average one of the four was waiting for
another's transaction to end, against none at 6,400/s. Whether this is the first limit was not
tested, for example with a single writer.

**Why partitions rescue the user index.** Users arrive in random order, so new entries land
all over the index. At 6,400/s Postgres wrote 15 MB of log per second with one large index,
and 8 MB with one index per week, about the same as without the index at all.

**This flatters partitions a little.** The benchmark sends events with the current time, so
they land in a new week that starts empty.

## Reads and writes together

12,800 events per second. The table shows events stored per second and ingest p99.

| Query clients | Before | Rollups | Rollups, user index, partitions | Final (3 runs) |
|---|---|---|---|---|
| 0 | 12,800, 2 ms | 12,800, 5 ms | 12,800, 4 ms | 12,800, 3 to 4 ms |
| 1 | 12,800, 38 ms | 12,800, 5 ms | 12,800, 41 ms | 12,800, 16 to 29 ms |
| 4 | 12,789, 197 ms | 12,798, 108 ms | 12,795, 175 ms | 12,800, 137 to 192 ms |
| 16 | **576, 57 s** | 2,171, 49 s | 5,646, 33 s | **12,788 to 12,797, 193 to 212 ms** |

```bash
git checkout step-3-bench-final # or step-3-bench-rollups, step-3-bench-partitions
make bench RUN=mixed EVENTS=10000000 RATE=12800 INDEXES=timeline BENCH_CPUS=8 BATCH_WAIT=0s REPLACE=1
```

**Why faster queries were not enough.** Each client sends its next query as soon as it has an
answer. Faster queries just mean more queries, until Postgres runs out of CPU: with 16
clients it used 4.0 of its 4 CPUs, with rollups alone and in the final version. Turning off parallel queries helped only
partly (7,488/s).

**The limit is what fixed it.** With 16 clients, 12 now wait in the server instead of
competing in Postgres. The quick queries pay for it: their median is about 22 ms instead of 2.
All four stay under 160 ms at p99. Set `MAX_QUERIES` to change the limit.

### At 51,200 events per second

This is above what holds with the new indexes, so it shows how each version fails.

| Query clients | Before | Rollups | Final |
|---|---|---|---|
| 0 | 51,200, p99 94 ms | 51,175, p99 194 ms | 51,172, p99 317 ms |
| 1 | 51,200, p99 638 ms | 51,113, p99 333 ms | 49,541, p99 2.0 s |
| 4 | 21,199 | 27,186 | **16,777** |
| 16 | 469 | 2,206 | 18,227 |

With 4 clients the final version stores less than step 2 did. The limit of 4 does not help
there, and there is one more index to update.

## What was decided

The rules were set before the first run of rollups:

- **Rollups stay** if ingest holds 12,800/s with 16 query clients, the three queries that use
  totals have a p99 under 1 s, and at least 25,600/s holds without queries. Rollups alone
  failed the first part. With the query limit the final version passes it, in three of three
  runs. The last part held in two of three.
- **Partitions stay** if they hold a rate with the user index that the single table does not.
  They do: 25,600/s against nothing.

Arye then chose to keep the user index and to limit queries to 4 at once.

## Predictions

Made before the runs, shortened here. The [design](design.md#predictions) quotes them in full.

| Question | Arye | Claude | Measured |
|---|---|---|---|
| Rollups, 4 query clients: how much is stored? | All, and ingest is back to what it holds without queries, about 50,000 | All of 12,800 | All of 12,800. At 51,200/s only 27,186/s |
| Do rollups change the held rate without queries? | It stays the same | Drops to 25,600; lock waits run out first | Drops to 25,600. The first limit is not known |
| Which query gains most and least? | Events per day; the user timeline | Top countries; the user timeline | Top countries (about 790 times), then events per day (about 400). The user timeline gains nothing |
| Do partitions change the 90-day queries? | Faster | The same or slightly slower | The same; weekly users 15 ms instead of 12 |
| Does 12,800/s hold with the user index and partitions? | Yes, a small index to update | Yes | Yes, up to 25,600/s |
| Without rollups, which queries take over 1 s at 100M events? | Top countries first | All four, top countries slowest | All but the user timeline. Top countries is slowest |


## Checks

- No acknowledged event was missing after any run, and none was stored twice.
- After every load, 260 query answers matched the expected ones.
- Tests compare the totals with a fresh count after four writers store the same 3,000 events
  twice, in different batches.

## Known problems

- **Ingest holds half of what it did.** Rollups alone already missed 51,200/s, though only
  just.
- **A retry must repeat its timestamp.** Postgres needs the partition key in the unique index,
  so the same `uuid` with another timestamp counts as a new event.
- **Queries can wait for a slow one.** The limit does not tell quick queries from slow ones.
- **Upgrading copies every event** at the first start, which takes time and free disk.
- **Not measured:** queries over a short date range, deleting old weeks, and other limits
  than 4. Not tested: an event arriving in the default partition while its week is being
  created.

## Raw results

[reports/](reports/) has the `report.json` of every run above, named by start time in UTC. The "before"
runs at 12,800/s are [step 2's](../step-2/reports/). The benchmark created the user index as
`candidate_timeline`; on `main` it is `events_timeline`.

| Tag | Commit in the report | What it is |
|---|---|---|
| `step-3-bench-before` | `827073f` | Step 2, for the "before" run at 51,200/s |
| `step-3-bench-rollups` | `b4a78f7` | Rollups |
| `step-3-bench-partitions` | `deb2d16` | Rollups and weekly partitions |
| `step-3-bench-final` | `8dfef16` | The same, with the query limit |

## Next

Step 4 tries columnar storage, for the questions that no total answers in advance.
