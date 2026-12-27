# Step 5: funnels, retention and identity

meltedfunnel now answers where people drop off and whether they come back. It also knows when two
IDs are the same person, including for events from before the login. Why, and what else was
considered, is in the [design](design.md).

**Result, at 100M events with 300,000 merged IDs:** a three-step funnel takes **0.24 s**, weekly
retention **0.57 s**. Every query stays under 0.7 s at p99 when it runs alone. Ingest does not
notice: at 12,800 events per second with 16 clients querying, its p99 is 5 to 11 ms.

**The price:** active users per week took 0.27 s in step 4 and takes 0.41 s now, because it counts
people instead of IDs. **Four funnels at once miss the 1 s limit** at 100M, at 1.7 s for three
steps and more for longer ones.

## Setup

The Mac, data (seed 1) and pass rules are those of [step 0](../step-0/README.md#setup), and the
containers those of [step 4](../step-4/README.md#setup): 4 CPUs and 8 GB each for Postgres and
ClickHouse. At most 4 queries run at once.

"With links" means that three in ten IDs logged in as another user of the same project. The
largest project has 27.8M events and 278,000 IDs. **Every result is one run unless marked.**

## Queries at 100M events

One client, 100 warm runs per query. Times are median / p99.

| Query | No links stored | With links | Memory, with links |
|---|---|---|---|
| **Funnel**, 3 steps in 7 days | 231 / 292 ms | **237 / 274 ms** | 370 MB |
| **Retention**, 13 weeks | 544 / 634 ms | **566 / 681 ms** | 667 MB |
| Active users per week | 387 / 541 ms | 413 / 459 ms | 498 MB |
| Funnel, 5 most common events | 438 / 462 ms | 460 / 474 ms | 633 MB |
| Funnel, 10 most common events | 619 / 685 ms | 649 / 662 ms | 758 MB |
| Funnel, 2 events in turns, 5 steps | 589 / 618 ms | 604 / 645 ms | 984 MB |
| Latest events of a person | 20 / 23 ms | 24 / 26 ms | 1 MB |

The queries of step 4 that do not count people took about the same time as there. With empty caches, the
funnel took 0.25 and 0.32 s, retention 0.72 and 0.65 s, one sample each.

**Links cost 3 to 7%** for the funnel, retention and weekly users. That compares runs with and
without stored links, on the same code. The code itself became slower too: weekly users took 272 ms
in step 4, and 387 ms now before any link exists. The likely cause is the lookup for each event,
but this was not profiled.

**Retention is slower than the funnel** because it reads all of the project's events. The funnel
reads only those with one of its three names.

**Merging is quick:** 320,000 logins in one batch were applied about 4 seconds after ClickHouse had
the events. 20,014 of them tried to merge two known users and were refused.

```bash
KEEP=1 EVENTS=100000000 REPEATS=1 QUERY_MEMORY_MB=0 COLD="unique_users funnel retention" \
  QUERIES=trend,unique_users,breakdown,timeline,browsers,person_timeline,funnel,retention,funnel_twice,funnel_again,funnel_5,funnel_10 \
  bench/run.sh queries # then again with LOGINS=1
```

## What breaks first: time or memory?

Four clients that ask for the same funnel at 100M events, with links.

| Funnel | Alone, median | Four at once, median / p99 | With a limit of 1,500 MB each |
|---|---|---|---|
| 3 steps | 237 ms | 1.5 / 1.7 s | 1.5 / 1.7 s |
| 5 most common events | 460 ms | 2.9 / 3.4 s | 3.0 / 3.2 s |
| 2 events in turns, 5 steps | 604 ms | 3.8 / 5.1 s | 4.8 / 5.4 s |
| 10 most common events | 649 ms | 4.2 / 4.8 s | 5.2 s, too few runs for a p99 |

**Time breaks first.** The largest of these needs about 1 GB, so four fit in ClickHouse's 8 GB. But
ClickHouse spreads one query over all its CPUs, and here four queries share the same four.

**The memory limit costs time before it stops a query.** ClickHouse writes part of its work to disk
once a query reaches half its limit. With 1,500 MB that happened in almost every run of the two
largest funnels, and never without a limit. Their medians were about a quarter higher.

```bash
KEEP=1 LOGINS=1 EVENTS=100000000 REPEATS=1 COLD= CLIENTS=4 QUERY_MEMORY_MB=0 \
  QUERIES=funnel,funnel_again,funnel_5,funnel_10 bench/run.sh queries # then without QUERY_MEMORY_MB
```

## The first version ran out of memory

The first run at 10M events failed. A funnel over the 10 most common events hit the limit of
1,500 MB in 8 of 20 projects, and in 13 with links.

It used `windowFunnel` with the mode `strict_once`, so that one page view cannot count as both
steps of "viewed a page, then viewed a page". That mode lists every combination of a person's
events that could still complete the funnel. With ten common steps, one busy person has a huge
number of them.

The default mode goes through a person's events once. The funnel now uses that. If an event name
appears twice, it first makes one row for each step that an event can be, ordered so that an event
can only follow others. The same funnel over 10 events now needs 86 to 90 MB at 10M events, in the
largest project.

## Reads and writes together

12,800 events per second at 10M events with links. The clients take turns with six queries: the
four of earlier steps, the funnel and retention. Three runs, lowest to highest.

| Query clients | Ingest p99 | Events per day, median | Funnel, median | Slowest p99 of any query |
|---|---|---|---|---|
| 0 | 1 to 4 ms | | | |
| 4 | 5 to 7 ms | 16 to 21 ms | 116 to 118 ms | 302 to 374 ms |
| 16 | **5 to 11 ms** | 418 to 472 ms | 512 to 581 ms | 804 to 971 ms |

**Heavy queries slow the quick ones, not ingest.** Events per day takes 4 ms alone. With 16 clients
it waits for one of the four places, behind funnels and retention. No event was lost: of 6.9
million, one was not sent in time and all others were stored.

```bash
LOGINS=1 RATE=12800 CLIENTS=4,16 EVENTS=10000000 REPEATS=3 \
  QUERIES=trend,unique_users,breakdown,timeline,funnel,retention bench/run.sh mixed # add REPLACE=1 if there are events already
```

## What was decided

The rules were set before the first run. All of them hold:

| Rule | Measured |
|---|---|
| Funnel, retention and weekly users with links at 100M within 1 s at p99 | 274, 681 and 459 ms |
| At 12,800/s with 16 query clients, at least 99% stored and p99 within 250 ms | All that were sent, 5 to 11 ms, in 3 of 3 |
| Every answer matches the one worked out in Go | All 540, in every run of the fixed version |
| A query that needs too much memory fails alone, with a clear error | Yes, see the first version. ClickHouse kept running |

So links stay a separate table that queries look up. Storing the person on every event was only
planned if links made a query miss 1 s.

## Predictions

| Question | Arye | Claude, after the 10M runs | Measured |
|---|---|---|---|
| How long do the funnel and retention take at 100M without links? | Up to 50 ms | 250 and 500 ms | 231 and 544 ms |
| How much do links slow weekly users? | Hardly | Up to 20% | 7%, but the new query is slower than step 4's even without links |
| How much memory does the three-step funnel need? | A few hundred MB | About 400 MB | About 400 MB |
| What gives out first, the 1 s limit or memory? | Latency | Latency | Latency, already with 3 steps and four at once |
| With 16 query clients, does ingest hold, and what happens to quick queries? | It holds, a quick query takes up to 60 s | | It holds. Quick queries take up to 0.72 s at p99 |

Arye first said about 25 MB for the memory. That followed wrong directions from Claude, and was
changed after a correction.

## Known problems

- **Several funnels at once are slow at 100M events.** A dashboard would ask for them together.
- **Retention reads the whole project** each time, so it grows with all of history.
- **A wrong merge cannot be undone** with a tool yet. The events keep their original IDs, so it is
  possible.
- **A funnel that names an event twice misses steps at exactly the same time.** Two events of one
  person with equal timestamps then never follow each other, so it can count too few people.
  Counting them exactly needs a sort of each person's events by `uuid` too. Funnels without a
  repeated event count such steps in either order.
- **The retention numbers look flat,** because generated users do not leave.
- **Not measured:** logins arriving during a mixed run, more than 300,000 links, one project
  larger than 27.8M events, and the highest rate that ingest holds.

## Raw results

[reports/](reports/) has the `report.json` of every successful run, named by start time in UTC. All
of them ran at commit `ab7012c`. The first version was commit `767308c`. Its runs stopped before
the measurements, so they have no report.

| Runs | Reports |
|---|---|
| 10M, without and with links | `150654`, `150805` |
| 10M, reads and writes together | `150955`, `155007`, `155415` |
| 100M, without links | `151518` to `151547` |
| 100M, with links | `152509` to `152538` |
| 100M, four at once, without and with the memory limit | `153455`, `154237` |

## Upgrading

Start the new server on the old database. It creates the table for links and applies the logins
that are already stored, once and in time order. After that, active users per week counts people,
so its numbers drop if your app already sends `$identify`.

To apply all stored logins again, for example after restoring an old backup of Postgres, stop the
server and run this in Postgres:

```sql
UPDATE copy_state SET logins_linked = false
```
