# The dashboard under load

A board asks six questions at the same moment, which nothing here did before. This is how long
that takes, what broke, and what a cache does about it. How the dashboard is built is in the
[design](design.md).

**Result, at 100M events:** a board was complete in 2.65 s and missed its limit of 2 s. It now takes
**1.87 s, and 2.00 s at p99**, which only just passes. A filter that took up to 3.6 s now takes at
most **0.56 s**. Two changes did that: properties are stored as names and values, and ClickHouse no
longer joins people the wrong way around. A cache makes a board that someone just opened free.

**What is still slow:** four viewers at once wait about 8 s when no cache helps them, as when they
open different boards.

## Setup

The Mac, data (seed 1, with logins) and pass rules are those of
[step 5](../step-5/README.md#setup): 4 CPUs and 8 GB each for Postgres and ClickHouse, and at most
4 queries at once. The board has events per day, top countries, browsers, active users per week, a
three-step funnel and retention. Its time runs from the first request to the last answer.

Each row is 100 boards at 100M events. Times are median / p99. The Mac was lightly used by other
work during some runs, so small differences mean nothing.

## A board at 100M events

| Viewers | First run | Second run |
|---|---|---|
| 1 | 2.65 / **2.83 s** | 2.67 / **2.78 s** |
| 4 at once | 10.6 / 11.2 s | 10.6 / 11.3 s |

**ClickHouse's CPU is the limit.** It used all of its 4 CPUs during the whole run. The server used
0.2% of its own and Postgres 0.6%. ClickHouse needed at most 4.4 of its 8 GB. Each query already
spreads over all CPUs when it runs alone, so running six together only makes them share.

**Running fewer at once is not enough.** One viewer, one run each:

| Queries at once | Board complete | Events per day, the first to arrive at 4 |
|---|---|---|
| 4 | 2.65 / 2.83 s | 59 ms |
| 2 | 2.32 / 2.47 s | 1,363 ms |
| 1 | 1.98 / 2.43 s | 959 ms |

Two or one are faster in total, but a viewer then looks at an empty board for about a second. So the
default stays at 4.

```bash
KEEP=1 LOGINS=1 EVENTS=100000000 REPEATS=1 CLIENTS=1,4 bench/run.sh board
KEEP=1 LOGINS=1 EVENTS=100000000 REPEATS=1 CLIENTS=1 MAX_QUERIES=2 bench/run.sh board # then 1
```

## First fix: a cache

The server keeps each answer in memory for a minute. Equal questions that arrive together run once.
For this run it kept them for 5 seconds, and each board was opened twice.

| Viewers | Without cache | First opening | Opened again |
|---|---|---|---|
| 1 | 2.65 / 2.83 s | 2.65 / 2.96 s | 0.3 / 0.8 ms |
| 4 at once | 10.6 / 11.2 s | **2.68 / 2.94 s** | **0.6 / 1.2 ms** |

This is the best case for a cache: all four viewers open the same board at the same moment. People
with different dates or filters share nothing.

```bash
QUERY_CACHE=5s KEEP=1 LOGINS=1 EVENTS=100000000 REPEATS=1 CLIENTS=1,4 bench/run.sh board
```

## A board while events arrive

10M events, 12,800 new ones per second, no cache, one run of a minute per row.

| Viewers | Board complete | Ingest p99 |
|---|---|---|
| 0 | | 2.1 ms |
| 1 | 0.23 / 0.29 s | 4.9 ms |
| 4 | 0.90 / 1.07 s | 5.2 ms |

All 2.3 million events that were sent were stored, and ClickHouse had them 0.3 s after the end.

```bash
LOGINS=1 RATE=12800 EVENTS=10000000 REPEATS=1 CLIENTS=1,4 bench/run.sh board
```

## What a filter costs

This is still before the second fix.

Each query alone at 100M events, without and with "browser is Chrome". 100 warm runs, except for
the two that were too slow for that: 38 and 33.

| Query | No filter | With the filter |
|---|---|---|
| Events per day | 20 / 23 ms | 512 / 553 ms |
| Funnel | 237 / 248 ms | 852 / 886 ms |
| Top countries | 341 / 375 ms | 610 / 653 ms |
| Browsers | 360 / 389 ms | 513 / 540 ms |
| Active users per week | 415 / 457 ms | **3.2 s** |
| Retention | 561 / 601 ms | **3.6 s** |

A filter parses the JSON text of every event it looks at. The last two look at all events of a
project, so they miss the limit of 1 s.

```bash
KEEP=1 LOGINS=1 EVENTS=100000000 REPEATS=1 COLD= bench/run.sh queries
```

## Second fix: split properties and a join

**Properties as names and values.** ClickHouse now stores them in a map that is spread over files by
name, so a query reads only a part of it and parses no JSON. [Why this way](design.md#server).

**The join.** That alone left two filtered queries over 2 s. ClickHouse guesses how many events match
a filter, and guessed far too few. So it put the matching events in a table in memory and looked up
every link between IDs, instead of the other way around. The server now forbids that swap.

| Query alone, median | JSON text | Names and values | And the join fixed | p99 now |
|---|---|---|---|---|
| Events per day | 20 ms | 18 ms | 18 ms | 21 ms |
| … browser is Chrome | 512 ms | 102 ms | 100 ms | 113 ms |
| Top countries | 341 ms | 45 ms | 55 ms | 58 ms |
| … browser is Chrome | 610 ms | 127 ms | 139 ms | 147 ms |
| Browsers | 360 ms | 85 ms | 80 ms | 83 ms |
| … browser is Chrome | 513 ms | 101 ms | 98 ms | 102 ms |
| Funnel | 237 ms | 233 ms | 229 ms | 239 ms |
| … browser is Chrome | 852 ms | 327 ms | 227 ms | 232 ms |
| Active users per week | 415 ms | 416 ms | 410 ms | 444 ms |
| … browser is Chrome | 3,217 ms | 2,132 ms | **450 ms** | 473 ms |
| Retention | 561 ms | 576 ms | 565 ms | 665 ms |
| … browser is Chrome | 3,640 ms | 2,570 ms | **556 ms** | 581 ms |

The board without a cache, before and after both changes, one run each after them:

| Queries at once | 1 viewer, before | 1 viewer, after | 4 viewers, after | Events per day, 1 viewer, after |
|---|---|---|---|---|
| 4 | 2.65 / 2.83 s | **1.87 / 2.00 s** | 7.8 / 8.5 s | 49 ms |
| 2 | 2.32 / 2.47 s | 1.66 / 1.77 s | 6.3 / 6.9 s | 648 ms |
| 1 | 1.98 / 2.43 s | 1.37 / 1.50 s | 5.0 / 5.6 s | 854 ms |

**The default stays at 4 queries at once.** The whole board is done sooner with fewer, but then
nothing appears for over half a second. With 4, half of the charts are there in 0.3 s.

**Not all of it is the code.** Converting also merged the table from 21 parts into 12, and into 6
for the last column. How much that gives was not measured apart.

**The price** is 11% more disk: 8.5 GB instead of 7.6. Converting 100M events took 216 s, and needed
1.2 times ClickHouse's size as extra disk. The first version of the conversion got stuck for 5
minutes in an `INSERT` of 34 million events, then retried and finished. It now sends a million at a
time. That ran once, without a problem.

## What was decided

The rules were set before the first run.

| Rule | Measured |
|---|---|
| The board is complete within 2 s at p99 for one viewer at 100M | Missed at first, 2.83 s. Just met now, 1.999 s in one run |
| Each query with a filter stays within 1 s at p99 when it runs alone | Missed at first, up to 3.6 s. Met now, at most 0.58 s |
| Ingest p99 stays within 250 ms with a board at 10M | Yes, 5 ms |

The design said to add a cache only if the board missed 2 s, so there is one. It makes a board that
others use cheap, but it cannot speed up a question that nobody asked yet. The second fix does.

## Predictions

| Question, at 100M events | Arye | Measured |
|---|---|---|
| How long until all six charts are there, for one viewer? | 100 ms | 2.65 s |
| Which chart arrives last? | The funnel | Retention, in 78 of 200 boards. The funnel in 18 |
| Events per day takes 20 ms. How long with "browser is Chrome"? | 50 ms | 512 ms |
| Four people open the board at once. How long does the last chart take? | 500 ms | 10.6 s |

## Known problems

- **One viewer only just meets the limit** at 100M events, so more events will miss it. Retention
  is the last chart every time. It reads the project's whole history.
- **Several viewers whose answers are not cached wait long:** ClickHouse's 4 CPUs are the limit.
- **One board took 4.3 s** with one query at once, before the second fix. The cause is unknown.
- **Not measured:** viewers who open different boards with a cache, a board with a filter, and the board
  while events arrive after the second fix.

## Raw results

[reports/](reports/) has the `report.json` of every run, named by start time in UTC.

| Runs | Reports | Commit |
|---|---|---|
| Board at 100M | `072353`, `073303` | `3113ae3` |
| Single queries at 100M | `074528` | `3113ae3` |
| At most 2 queries and 1 query at once | `080033`, `080727` | `3113ae3` |
| Board at 100M with a cache | `081436` | `e4ece90` |
| Board at 10M while events arrive | `082712` | `3113ae3` |
| Names and values: single queries, board | `084242`, `085252` | `890658b` |
| With the join fixed: single queries | `091715` | `fd88756` |
| With the join fixed: board with 4, 2 and 1 queries at once | `092430`, `093319`, `094108` | `fd88756` |
