# Step 4: ClickHouse

Postgres still accepts every event. A worker inside the server copies them to ClickHouse about
once a second, and all queries read from there. Why, and what else was considered, is in the
[design](design.md).

**Result, at 100M events:** a breakdown by a property that nobody counted in advance takes
**0.38 s instead of about 7**. All other queries stay under 0.4 s at p99. With 16 clients
querying at 12,800 events per second, ingest p99 is **5 ms instead of 173**.

**The price:** queries that step 3 answered from totals in under 1 ms now take 20 to 360 ms at
100M. Charts lag about a second. There is a second database to run, and after five weeks it
holds the only copy of the events. Without queries, ingest holds no more than before: 25,600
events per second, in two of three runs.

## Setup

The Mac, data (seed 1) and pass rules are those of [step 0](../step-0/README.md#setup). The load
client has 4 CPUs, runs use 256 connections, one event per request and 4 writers, and at most 4
queries run at once. Docker has 18 CPUs and 26 GB.

| | Code | Postgres | ClickHouse |
|---|---|---|---|
| **A** | Step 3 | 4 CPUs, 8 GB | |
| **B**, the control | Step 3 | 8 CPUs, 16 GB | |
| **Step 4** | Step 4 | 4 CPUs, 8 GB | 4 CPUs, 8 GB |

Step 4 has twice the database hardware of step 3. The control shows what that alone would have
gained.

**Every result is one run unless marked.** Step 4's writes and mixed runs were repeated twice.

## Queries at 100M events

One client, 100 warm runs per query. The limit is 1 s at p99.

| Query | B, median | Step 4, median | Step 4, p99 |
|---|---|---|---|
| Events per day | 0.4 ms | 20 ms | 21 ms |
| One user's latest events | 0.5 ms | 16 ms | 18 ms |
| Active users per week | 153 ms | 272 ms | 295 ms |
| Top countries | 0.4 ms | 359 ms | 382 ms |
| **Top browsers**, not counted in advance | **6.6 s** | **377 ms** | 414 ms |

B's browsers were timed directly in Postgres, 11 times: 6.3 to 7.0 s, and 10.1 s once. Step 3 with
4 CPUs took 7.2 to 7.7 s. **Twice the hardware does not fix it**, because Postgres gives one query
two extra workers by default. Other settings were not tried.

With empty caches, step 4's queries took 120 to 538 ms, one sample each.

**Why ClickHouse is faster here.** For browsers, Postgres reads the whole table, 30 GB. ClickHouse
goes straight to one project and event name through the sort key, and reads 9.1M of the 100M events
and one large column, `properties`.

**Why it is slower for the other queries.** Step 3 reads a total that is already there. ClickHouse
counts the events each time.

```bash
git checkout step-3
COMPOSE_FILE=compose.yaml:control.yaml EVENTS=100000000 REPEATS=1 bench/run.sh queries # B
git checkout step-4-bench
docker compose --profile observability up -d --build # upgrades, then wait until it is finished
KEEP=1 EVENTS=100000000 REPEATS=1 bench/run.sh queries
```

`control.yaml` is [here](control.yaml).

## Reads and writes together

12,800 events per second at 10M events. In step 4's three runs, one
of 9.2 million events was not sent in time. All others were stored.

| Query clients | A: ingest p99 | B: ingest p99 | Step 4: ingest p99 (3 runs) |
|---|---|---|---|
| 0 | 2 ms | 2 ms | 2 to 3 ms |
| 1 | 8 ms | 54 ms | 3 to 5 ms |
| 4 | 153 ms | 55 ms | 4 to 5 ms |
| 16 | 173 ms | 165 ms | **4 to 5 ms** |

**Queries no longer touch ingest**, because they run in another database. What runs out now is
ClickHouse's CPU: with 16 clients it used all 4, while Postgres stayed at about 1. So queries wait
for each other instead: with 16 clients their medians are 295 to 406 ms, against 18 to 80 ms in A.
Their p99 is at most 525 ms.

```bash
RATE=12800 EVENTS=10000000 REPEATS=3 bench/run.sh mixed # add REPLACE=1 if there are events already
```

## Writes

A ramp from 6,400 events per second, doubling every 60 seconds, without queries.

| | Held | Next rate |
|---|---|---|
| A | 25,600/s | 51,200/s: stored 50,986/s, p99 389 ms (the limit is 250) |
| B, run 1 | 6,400/s | 12,800/s: 0.15% not sent in time (the limit is 0.1%) |
| B, run 2 | 25,600/s | 51,200/s: stored 48,975/s, p99 2.4 s |
| Step 4, run 1 | 25,600/s | 51,200/s: stored 50,736/s, p99 1.8 s |
| Step 4, run 2 | 6,400/s | 12,800/s: all stored, p99 346 ms |
| Step 4, run 3 | 25,600/s | 51,200/s: stored 51,199/s, p99 1.8 s |

Without totals and query indexes, writes are smoother: at 25,600/s, p99 is 2.6 ms in both step 4
runs that got there, against 99 ms in A. The rate that holds did not change.

**Short stalls set the limit, not CPU.** At 51,200/s Postgres used about 1 of its 4 CPUs. A few
times a minute, commits waited up to two seconds, with sessions waiting for the log to reach the
disk. Everything here shares one disk through Docker, and the control stalls too, so ClickHouse is
not needed for it to happen. What causes the stalls was not found.

```bash
START=6400 EVENTS=10000000 REPEATS=3 bench/run.sh ingest
```

## How far charts lag

- **While copying keeps up:** 99% of events were in ClickHouse within 1.0 to 1.2 s at 12,800/s, and
  within about 2.5 s at 51,200/s. The lag does not grow.
- **ClickHouse killed for a minute at 12,800/s:** every event was still accepted, with a p99 of
  3.5 ms. The lag reached 66 s. After the restart, the worker caught up while the run went on.
  Nothing was lost or stored twice.
- **Backlog:** the upgrade copied 100M events in about three minutes.

```bash
RATE=12800 EVENTS=10000000 REPEATS=1 bench/run.sh outage
```

## Disk

| 100M events | Events | Indexes and totals |
|---|---|---|
| Step 3, Postgres | 30.3 GB | 35.8 GB of indexes, plus the totals |
| Step 4, Postgres | 30.3 GB | 8.9 GB |
| Step 4, ClickHouse | 7.6 GB | |

`properties` takes 4.3 GB of ClickHouse's 7.6, and `uuid`, which is random and hardly compresses,
1.6 GB. These runs kept all weeks in Postgres (`KEEP_WEEKS=0`). Normally only five weeks stay.

## What was decided

The rules were set before the first run. Step 4 stays, because all of them hold:

| Rule | Measured |
|---|---|
| At 12,800/s with 16 query clients, at least 99% stored and p99 within 250 ms | All stored, 4 to 5 ms, in 3 of 3 |
| All queries at 100M, browsers included, within 1 s at p99 | At most 414 ms |
| Ingest holds 25,600/s in at least 2 of 3 runs | 2 of 3 |
| 99% of events visible within 5 s | At most about 2.5 s, except while ClickHouse was down |
| Every check passes | Yes |

The control fails the second rule, so more hardware alone would not have been enough. Properties
stay plain JSON text: a `JSON` column was only planned if browsers missed 1 s.

## Predictions

| Question | Arye | Claude | Measured |
|---|---|---|---|
| What does step 3 still answer within 1 s at 100M? | All but the user timeline | | The four queries, timeline included. Browsers take over 7 s |
| Fastest and slowest in ClickHouse? | Top countries fastest | Events per day fastest, top countries slowest at 1 s | The timeline is fastest, just ahead of events per day. Top countries is slowest of the four, at 0.36 s |
| What rate does ingest hold? | About 120,000/s | 51,200/s | 25,600/s |
| What runs out first with 16 query clients? | ClickHouse's connections, or something else in it | ClickHouse's CPU | ClickHouse's CPU. Copying did not suffer |
| How far behind are charts? | About 1 s, not growing | 1 to 2 s, not growing | About 1 s, not growing |
| Disk for 100M events in ClickHouse? | 4 GB | 5 GB | 7.6 GB |

## Known problems

- **No charts while ClickHouse is down.** Events are still stored.
- **ClickHouse needs a backup.** After five weeks it has the only copy.
- **A retry that arrives after its week was dropped** is stored twice.
- **Quick queries got slower** under load, because all of them now need ClickHouse's CPU.
- **Not measured:** dropping weeks during a benchmark (only tested), fewer CPUs for ClickHouse, and
  Postgres with more workers per query.

## Raw results

[reports/](reports/) has the `report.json` of every run, named by start time in UTC, and the control's
browser times. Step 3's code is the tag `step-3`. Step 4 ran at commit `3da271e`, tagged
`step-4-bench`. Later changes to the loader only affect its `VACUUM`, which ClickHouse's queries do not depend on.

| Runs | Reports |
|---|---|
| A | `102023`, `102615` |
| B | `103210`, `103601`, `104230`, and `111527` to `111602` at 100M |
| Step 4 at 10M | `112139` to `113356` |
| Step 4 at 100M | `114316` to `114405` |
| Repeats | `114717` to `120027` |

## Upgrading

Start the new server on the old database. Run only one server until the upgrade is finished. It
does the rest:

1. It adds a transaction number to the events table and builds one index on it. Events are not
   rewritten. A database from before step 3 is also split into weekly partitions first, which
   needs as much free disk as the events use.
2. The worker copies the old events, about 400,000 at a time, and new ones alongside. Queries
   stay on Postgres meanwhile.
3. When ClickHouse has the same events, for each project and week, queries move there. The
   totals and the query indexes in Postgres are dropped.
4. Weeks older than `KEEP_WEEKS` (5) are dropped from Postgres. Set it to `0` before the
   upgrade to keep them.

## When copying stops

Events are still accepted. `mf_copy_lag_seconds` keeps rising, and the server's log says why.
It tries again every five seconds.

| The log says | What happened |
|---|---|
| `no such host`, `connection refused` or a timeout | ClickHouse is down. Copying continues when it is back |
| `ClickHouse has … events, but … were copied to it` | The two databases do not belong together, for example because one was deleted or restored from an older backup |
| `was this database restored?` | Postgres was restored into a new database, where transaction numbers start over |

To bring back a database, use a backup that the server made: see [Restore](../operations.md#restore).

**After restoring both databases by other means**, from copies of the same moment taken while the server was
stopped, tell Postgres which events are copied. Run this before the server starts:

```sql
BEGIN;
UPDATE events SET stored_xid = CASE WHEN stored_xid < copied_below THEN '0'::xid8
                                    ELSE pg_current_xact_id() END FROM copy_state;
UPDATE copy_state SET copied_below = pg_current_xact_id();
COMMIT;
```

It rewrites every event that Postgres still has. It must not be used if a batch was
unfinished, which is when `copying_below` in `copy_state` or `to_page` in `copy_old_weeks` is
set.

## Next

Step 5 adds funnels, retention and identity merging. They need the raw events, which ClickHouse can
now read quickly.
