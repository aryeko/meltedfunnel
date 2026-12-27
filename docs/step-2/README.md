# Step 2: batching and deduplication

The server no longer runs one insert per event. Events from all requests go into a queue in
memory, and 4 writers store whatever is queued in one transaction each. A client still gets
`ok` only after its event is committed.

A unique index makes retries safe: an event whose `uuid` its project already has is skipped.

```sql
CREATE UNIQUE INDEX events_project_uuid ON events (project_id, uuid);
```

**Result:** with one event per request, the rate that holds went from **25,600 to 51,200
events per second** at 1M events, both without and with the unique index.
At 10M events it went from **12,800 to 51,200**.

- **Batching** makes many events share one log flush. At 102,400 events per second a batch
  held about 28 events.
- **Waiting for fuller batches made it worse.** With a 10 ms wait only 12,800 held, less
  than with no batching. The default is no added wait.
- **Queries hurt writes less.** Four clients running queries no longer cut ingest in half, in
  one run. Sixteen still stop it almost completely.
- **The log flush is still the limit**, but now through short stalls, not steady load. No
  CPU ran out.

## Setup

The machine, containers, data and pass rules are those of [step 0](../step-0/README.md#setup),
except that the load client may use **8 CPUs instead of 4**. So compare these numbers with
the "before" runs here, not with the tables of steps 0 and 1.

"Before" is step 1 with its two indexes, measured the same night. Every run has those two
indexes. Runs use 256 connections and one event per request unless stated.

**Many results here are single runs**, and are marked so. The main comparison has three.

## Writes

### From 1M events

A ramp from 6,400 events per second, doubling every 60 seconds.

| | Runs that held 25,600/s | Runs that held 51,200/s | Stored at the first failing rate |
|---|---|---|---|
| Before | 3 of 3 | 0 of 3 | 28,000 to 28,500/s at 51,200/s |
| Batching, 10 ms wait | 0 of 3 | | 21,000 to 21,100/s at 25,600/s |
| **Batching** | 3 of 3 | **3 of 3** | 101,700 to 102,100/s at 102,400/s |
| **Batching and the unique index** | 3 of 3 | **3 of 3** | 96,400 to 96,800/s at 102,400/s |

At 102,400 batching stored nearly everything, but p99 was 435 to 839 ms. The ramp doubles
the rate each time, so the real limit is somewhere between 51,200 and 102,400.

```bash
git checkout step-2-bench-batching # or step-2-bench-base, step-2-bench-dedup
make bench RUN=ingest INDEXES=trend,unique_users_sorted START=6400 BENCH_CPUS=8 BATCH_WAIT=0s REPLACE=1
```

**Why the wait hurts.** Each connection waits for its answer before it sends again. With
256 connections and 10 ms per answer, at most 25,600 requests per second can be sent.

**More connections** (one run each): with 2,048, batching held 102,400/s and the 10 ms wait
held 51,200/s. Before batching, 2,048 connections still held only 25,600/s, so connections
alone are not the gain. At 204,800/s the load client could not keep up, so the server's own
limit with 2,048 connections is unknown.

**Bigger requests** (one run each, with the unique index): 10 and 100 events per request both
held 51,200/s. At 102,400/s they kept up, but p99 was 262 and 322 ms.

### From 10M events

| | Runs that held | Next rate |
|---|---|---|
| Before | 12,800/s (1 of 1) | 25,600/s: p99 476 ms |
| Batching | 51,200/s (1 of 1) | 102,400/s: stored 90,900/s |
| Batching and the unique index | 51,200/s (2 of 2) | 102,400/s: stored 84,600/s |

The unique index costs no held rate, and about 7% of the peak. Its uuids carry the current
time here, as from a real client.

```bash
git checkout step-2-bench-uuid-now
make bench RUN=ingest EVENTS=10000000 INDEXES=trend,unique_users_sorted START=6400 BENCH_CPUS=8 BATCH_WAIT=0s REPLACE=1
```

## Where the time goes

Batching without the unique index, average of a stage, range over three runs:

| | 25,600/s | 51,200/s | 102,400/s |
|---|---|---|---|
| Latency at the client | 0.8 to 1.0 ms | 5 to 8 ms | 115 to 373 ms |
| Time inside the server | 0.5 ms | 0.9 ms | 1.9 to 2.1 ms |
| One batch: insert and commit | 0.3 ms | 0.5 ms | 1.0 to 1.1 ms |
| Events per batch | 2 | 6 | 27 to 29 |
| Writers busy, of 4 | 3.8 | 3.9 | 3.9 |
| CPU of the server, of 4 | 1.3 to 1.4 | 1.8 to 1.9 | 2.7 to 2.8 |
| CPU of Postgres, of 4 | 0.9 | 1.1 to 1.2 | 1.5 |

At 102,400/s nearly all of the latency is outside the server: requests wait in the load
client for one of the 256 connections. The client counts from when a request should have
been sent, so that wait shows.

They wait because of **stalls**. In a quiet second p99 is about 5 ms. But ten or more times a
minute Postgres stores far less for a fraction of a second, and with 256 connections the
backlog then takes seconds to clear.

**The stalls are commits waiting for the log flush.** With that wait turned off
(`synchronous_commit=off`), 102,400/s held in two of two runs, with a p99 of 116 and 146 ms.
At 51,200/s p99 fell from about 150 ms to 2 ms. As in step 0, this is a diagnosis and not a
fix: a crash could lose acknowledged events.

**What blocks the flush is only partly known.**

- At 102,400/s Postgres starts a checkpoint about every 6 seconds. The moments when it syncs
  files to disk were 6 to 7% of the time, but 84% of the slow moments (201 of 240 slots of
  50 ms). It stored about 22,000/s during a sync and 107,000/s outside one.
- But removing checkpoints did not help. With `max_wal_size` at 40 GB and log files made in
  advance, stalls were rarer and longer (up to 0.9 s): 51,200/s failed in two of three runs. An
  earlier run at 16 GB had to create new log files as it went, and failed there too.

A likely explanation is that table and index pages must reach the disk at some point, and the
log flush waits behind them. That was not tested, for example with the log on its own disk.

## Reads and writes together

12,800 events per second on 10M events, with the unique index, in one run. The step 1 numbers
are [its three runs](../step-1/README.md#reads-and-writes-together), whose load client had 4
CPUs instead of 8.

| Query clients | Events stored | Step 1 | Ingest p99 | Weekly users, median | Step 1 |
|---|---|---|---|---|---|
| 0 | 12,800/s | 12,800/s | 2 ms | | |
| 1 | 12,800/s | 12,800/s | 38 ms | 0.24 s | 0.24 s |
| 4 | **12,800/s** | 6,100 to 6,600/s | 197 ms | 0.7 s | 0.8 s |
| 16 | **580/s** | 555 to 602/s | 57 s | 1.9 s | 1.9 s |

```bash
git checkout step-2-bench-uuid-now
make bench RUN=mixed EVENTS=10000000 RATE=12800 INDEXES=trend,unique_users_sorted BENCH_CPUS=8 BATCH_WAIT=0s REPLACE=1
```

**With four clients, all events are now stored.** When queries take Postgres's CPU, events
wait in the queue and the next batch is simply bigger: 8 events on average, against 1 without
queries. One insert per event had no such way out.

**With 16 clients nothing improved.** All 16 database connections were in use, and the four
writers share them with the queries. Giving the writers their own connections is a likely
fix, not tested.

## Low traffic

p99 stays within 0.3 ms of what it was, in one run each:

| Events per second | Before | Batching and the unique index |
|---|---|---|
| 100 | 1.7 ms | 1.8 ms |
| 200 | 1.1 ms | 1.3 ms |
| 400 | 0.5 ms | 0.7 ms |

```bash
git checkout step-2-bench-uuid-now # or step-2-bench-base
make bench RUN=ingest INDEXES=trend,unique_users_sorted START=100 MAX_RATE=400 BENCH_CPUS=8 BATCH_WAIT=0s REPLACE=1
```

## Retries

In one run every 20th request was sent a second time. It held 51,200/s, and each of the 10.6M
events was stored exactly once.

```bash
git checkout step-2-bench-dedup
make bench RUN=ingest INDEXES=trend,unique_users_sorted START=6400 BENCH_CPUS=8 BATCH_WAIT=0s REPEAT_EVERY=20 REPLACE=1
```

## Predictions

Made before the runs, shortened here.

| Question | Arye | Claude | Measured |
|---|---|---|---|
| What holds with one event per request, and what runs out? | About 10 times more, 120,000/s; the disk, because of the log | 51,200/s; the server's CPU | 51,200/s, twice as much. The log flush runs out, as Arye predicted; the server used at most 2.8 of 4 CPUs |
| And with 100 events per request? | Goes up | 102,400/s; Postgres's CPU | 51,200/s (one run) |
| What does the unique index cost? | About 10% | No held rate; 15 to 25% of the peak | No held rate. 7% of the peak at 10M events; 16% at 1M (one run with realistic uuids) |
| Does p99 at low load change? | Worse, if a batch waits to fill | Within 1 ms without a wait | Within 0.3 ms without a wait (one run) |
| What does a 10 ms wait change? | | Holds only 12,800/s; about 10 ms more p99 at low load | 12,800/s, 3 of 3. p99 at 6,400/s rose from 0.6 to 10.6 ms |

Whether step 0 was limited by its 16 connections or by the flush was also predicted, but not
measured.

## Checks

- No acknowledged event was missing after any run, and none was stored twice.
- After every load, 260 query answers matched the expected ones.
- Tests cover a request that ends before its events are queued, two writers storing the same
  events in opposite orders, and one event that Postgres rejects. A rejected event fails alone.

## Known problems

- **Stalls** decide the rate, and their cause is only partly known.
- **The first runs with the unique index used unrealistic uuids.** They carried a time from
  the loaded 90 days, so they landed in the middle of the index. Real clients send the
  current time, which goes at its end. Those are the runs of `step-2-bench-dedup`: the 1M
  table, bigger requests and retries. With realistic uuids, one run at 1M also held
  51,200/s, but stored 85,200/s at 102,400/s instead of 96,400 to 96,800. At 10M the old uuids held only 25,600/s (one run). Neither difference is
  explained.
- **Two runs ended early**, because the load client reached its 2 GB memory limit. Only their
  finished stages count, from their logs, and they have no report. The client on `main` has
  4 GB; at the tags below it still has 2 GB, which 102,400/s nearly fills.
- **Not measured:** other numbers of writers, 64 database connections, bigger requests before
  batching, and repeats of the single runs above.
- **Partitioning by time will clash with the unique index.** Postgres then needs the time in
  every unique index, so the same `uuid` with another timestamp would count as new.

## Raw results

[reports/](reports/) has the `report.json` of every completed run, named by start time in UTC. The
benchmark creates step 1's indexes with a `candidate_` prefix. The code on `main` is one
commit, so each measured version has its own tag:

| Tag | Commit in the report | What it is |
|---|---|---|
| `step-2-bench-base` | `e103a83` | Step 1, plus options to diagnose it |
| `step-2-bench-batching` | `208f29a` | Batching |
| `step-2-bench-dedup` | `90ab582` | Batching and the unique index |
| `step-2-bench-uuid-now` | `c02e675` | The same, with realistic uuids in the load client |

## Next

Step 3 splits the table by time and adds rollups. It has to settle how a retry is found when
the unique index covers only one part of the table.
