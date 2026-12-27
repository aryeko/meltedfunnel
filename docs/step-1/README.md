# Step 1: indexes

The same table as [step 0](../step-0/README.md), now with two indexes. The server creates
them when it starts:

```sql
CREATE INDEX events_trend ON events (project_id, event, timestamp);
CREATE INDEX events_unique_users
    ON events (project_id, date_trunc('week', timestamp, 'UTC'), distinct_id, timestamp);
```

**Result:** at 10M events every query now finishes well within one second. Weekly users,
the only one that failed, went from **1.23 s to 0.18 s**. Ingest holds **12,800 events per
second** in every run, and 25,600 in most; step 0 held 25,600 in all.

- **Reads:** two queries gained a lot, one a little, and top countries nothing.
- **Writes:** every index adds data to flush. A third index, for one user's events, made
  that query 700 times faster but **broke ingest at 10M events**, so it was rejected.
- **The surprise:** the right index was not enough. Postgres kept picking the wrong one
  until the server stopped reusing query plans.

## Setup

The machine, containers, data and pass rules are those of [step 0](../step-0/README.md#setup).
Every number here is from the night of 26 December 2026, with three repeats unless stated.
The runs without an index were repeated too, so before and after are from the same night.

Indexes existed before the data was loaded, so they grew by inserts as in real use.

## Candidates

| Name | Columns | Meant for | Bytes per event at 10M |
|---|---|---|---|
| `trend` | project, event, time | Events per day, top countries | 92 |
| `unique_users` | project, time, plus user | Weekly users | 83 |
| `unique_users_sorted` | project, week, user, time | Weekly users | 76 |
| `timeline` | project, user, time, uuid | One user's latest events | 100 |

An event itself takes 303 bytes.

## Reads

The two chosen indexes at 10M events. One client, median of a warm run.

| Query | No index | Two indexes | |
|---|---|---|---|
| Events per day | 283 to 285 ms | 159 to 160 ms | 1.8 times faster |
| Active users per week | **1,222 to 1,234 ms, fails** | 180 to 181 ms | 6.8 times faster |
| Top countries | 294 to 299 ms | 301 to 302 ms | No gain |
| One user's latest events | 229 to 231 ms | 148 to 149 ms | 1.5 times faster |

```bash
git checkout e1c5a3a # creates no index itself
make bench RUN=queries EVENTS=10000000 INDEXES= REPLACE=1
make bench RUN=queries EVENTS=10000000 INDEXES=trend,unique_users_sorted REPLACE=1
```

The [plans at 10M events](plans-10m/) show why:

- **Weekly users** no longer sorts 2.8M rows. The index already holds them by week and
  user, so Postgres reads them in order and counts.
- **Events per day** reads only the index, but still counts 896,000 entries.
- **Top countries** still scans the table. The country is inside `properties`, so the index
  can find the rows but Postgres must read each one, and it needs 9% of the table.
- **One user's events** borrows the weekly users index. It then reads and sorts all 34,529
  events of that user to return 101.

**With empty caches** the indexes can make a first run slower: weekly users took 1.1 to
2.1 s against 1.3 to 1.4 s without an index, and events per day 0.5 to 0.9 s against 0.3 to
0.6 s.

### Why Postgres picked the wrong index

With good indexes in place, weekly users first took **3.1 to 3.3 s**, more than twice as
slow as with none.

The database driver prepares each query once and reuses it. After five runs Postgres may
also reuse one plan for all values. That generic plan doesn't know the date range, so it
expects a few thousand rows where there are 2.8M, and picks an index that is bad for so
many.

To test this, each query was planned both ways on the same data
([script](diagnosis/plans.sql), [output](diagnosis/plans.txt)). With `trend`,
`unique_users_sorted` and `timeline` in place:

| Query | Planned with its values | Generic plan |
|---|---|---|
| Events per day | 170 to 184 ms | 169 to 185 ms |
| Active users per week | **199 to 205 ms** | **3,208 to 3,220 ms** |
| Top countries | 328 to 330 ms | 524 to 537 ms |

The fix: the server now plans every read query with its real values. Planning took under
0.3 ms in the saved plans. Inserts still reuse their plan.

## Writes

### From 1M events

A short ramp with one event per request: 6,400, 12,800, 25,600 and 51,200 per second. No
set held 51,200.

| Indexes | Runs that held 12,800/s | Runs that held 25,600/s | Reached at 51,200/s |
|---|---|---|---|
| None | 3 of 3 | 3 of 3 | 32,500 to 32,600/s |
| `trend` | 3 of 3 | 3 of 3 | 31,100 to 31,800/s |
| `unique_users` | 3 of 3 | 3 of 3 | 31,600 to 32,300/s |
| `unique_users_sorted` | 2 of 3 | 2 of 3 | 30,900/s |
| `timeline` | 2 of 3 | 2 of 3 | 27,500 to 30,300/s |
| `trend` + `unique_users_sorted` | 3 of 3 | 2 of 3 | 30,100 to 30,400/s |
| Those two + `timeline` | 3 of 3 | 2 of 3 | 28,200 to 29,100/s |

A run stops at its first failing rate, so a run that missed 12,800 never tried 25,600.

```bash
make bench RUN=ingest INDEXES=trend,unique_users_sorted START=6400 MAX_RATE=51200 REPLACE=1
```

The two chosen indexes also ran the full ramp of step 0, from 100 events per second. All
four runs held 12,800, and three of four held 25,600 (the fourth had a p99 of 366 ms).
Counting both ramps, 25,600 held in **5 of 7 runs**. That is too close to the limit, so
this step counts as 12,800.

```bash
make bench RUN=ingest INDEXES=trend,unique_users_sorted REPLACE=1
```

The top rate drops by only about 7% with two indexes. As in step 0, the log flush is what runs
out: commits share flushes, so more data per event costs less than one flush per event.

### From 10M events

The indexes no longer fit in Postgres's 128 MB cache, and `timeline` becomes a problem.
Here is 12,800 events per second for 60 seconds:

| Indexes | Runs that held | p99 | Log written, average |
|---|---|---|---|
| None | 3 of 3 | 0.8 to 1.0 ms | 5 MB/s |
| `trend` | 3 of 3 | 0.9 to 1.4 ms | 7 to 9 MB/s |
| `unique_users_sorted` | 3 of 3 | 1.0 to 1.2 ms | 7 MB/s |
| `trend` + `unique_users_sorted` | 3 of 3 | 1.1 to 1.3 ms | 9 to 10 MB/s |
| `timeline` | **0 of 3** | 282 to 367 ms | 17 to 21 MB/s |
| All three | **0 of 3** | 326 to 376 ms | 24 MB/s |

```bash
make bench RUN=ingest EVENTS=10000000 START=12800 MAX_RATE=12800 INDEXES=timeline REPLACE=1
```

It is not slow all the time. The median stays at 0.3 ms, but a few times a minute every
insert waits for 0.2 to 0.7 s. With `timeline`, Postgres writes three to four times as much log as
with no index.
The likely reason: users arrive in random order, so inserts touch pages all over that
index, and Postgres logs a whole page the first time it changes after a checkpoint. More
log also means more checkpoints. Half of the stalls (10 of 20) overlapped the moment a
checkpoint was syncing files to disk; the others are unexplained.

### The choice

The rule, agreed before the runs: the chosen set must hold 12,800 events per second.
Every set with `timeline` breaks it at 10M events, so that index is out. The price is one
user's events in 148 ms instead of 0.3 ms.

`unique_users` is out because weekly users stayed slower with it (2.5 to 2.6 s) than with
no index at all.

## Reads and writes together

12,800 events per second on 10M events, as in step 0.

| Query clients | Events stored | Step 0 | Ingest p99 | Weekly users, median | Step 0 |
|---|---|---|---|---|---|
| 0 | 12,800/s | 12,800/s | 1 to 2 ms | | |
| 1 | 12,800/s | 12,800/s | 79 to 372 ms | 0.24 s | 1.7 s |
| 4 | **6,100 to 6,600/s** | 5,300 to 5,500/s | 29 to 31 s | 0.8 s | 5.5 to 5.6 s |
| 16 | **555 to 602/s** | 240 to 260/s | 57 s | 1.9 s | 12.5 to 14.3 s |

```bash
make bench RUN=mixed EVENTS=10000000 RATE=12800 INDEXES=trend,unique_users_sorted REPLACE=1
```

**Indexes don't solve this.** Queries are faster, but clients never pause, so they just run
more of them. Postgres still uses all 4 CPUs from four clients on. Top countries is now the
slowest query, because it still scans the table.

With one client, one of three runs missed the 250 ms limit for ingest; in step 0 none did
(37 to 38 ms).

## Predictions

Made before the runs, shortened here. Both sets were made before `unique_users_sorted` was
added as a candidate.

| Question | Arye | Claude | Measured |
|---|---|---|---|
| Which query gains most and least? | One user's events; top countries | The same | Yes for each query's best index: 0.3 ms for one user's events, and nothing for top countries. In the chosen set weekly users gains most |
| What happens to ingest? | If each index adds a log record, throughput drops by 4 | Holds 12,800, fails at 25,600; the log flush runs out first | The top rate drops by about 7%. 12,800 always holds, 25,600 in 5 of 7 runs. The flush is the limit |
| Which index costs writes most? | `timeline` | `timeline` | Yes |
| Which is bigger, table or indexes? | Table | No prediction | Table: 303 bytes per event against 168 for two indexes |
| Which query fails first as data grows? | Top countries | Weekly users | Not reached: none fails at 10M. Top countries is the slowest there |

## Checks

- After every load, 260 query answers matched the expected ones, with every index set.
- No acknowledged event was missing after any run.

## Known problems

- **Occasional stalls.** Three short-ramp runs from 1M events failed because of long
  stalls: at 12,800/s with `unique_users_sorted` (0.9 s) and with `timeline` (1.0 s), and
  at 25,600/s with the two chosen indexes (1.4 s). These did not overlap a checkpoint
  sync, and the cause is unknown. No run without an index had one.
- **Single indexes were timed before the plan fix**, so their query reports show generic
  plans. Compare them with each other, not with the final runs. Their `plan-*.txt` files
  are left out, because they showed a different plan from the one that was timed.
- **100M events was not measured** in this step.
- **Upgrading a large database takes time.** The server builds the indexes at its first
  start and accepts no events until they are built.
- **Retried events are still stored twice.** Neither index makes an event unique.

## Raw results

[reports/](reports/) has the `report.json` of every run, named by start time in UTC. The
benchmark creates these indexes with a `candidate_` prefix; the server's have the same
columns.

| Runs | Commit in the report | Same code on `main` |
|---|---|---|
| Single indexes; three indexes before the plan fix | `280cf6e` | None: `e1c5a3a` without the fix |
| All others | `31ccdbc` | `e1c5a3a` |

The first full ramp with the two indexes (`20261227-023701`) stopped after one repeat: at
51,200 the load client could not keep up, so that stage says nothing about the server. Its
lower rates count above, and three more repeats followed.

## Next

Ingest is still limited by flushing the log once per insert, and every index adds to it.
Step 2 stores many events per commit.
