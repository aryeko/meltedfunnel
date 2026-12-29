# Results of all steps

Every number was measured on the same Apple M5 Max (36 GB, macOS), in Docker with fixed CPU and memory limits.
The step links lead to the commands, raw reports and remaining problems. **Three things changed along the
way,** so read across a row with care:

- **Load client:** 4 CPUs in steps 0, 1, 4 and 5, but 8 in steps 2 and 3.
- **Databases:** Postgres has 4 CPUs and 8 GB in every step. From step 4, ClickHouse has the same again.
- **Repeats:** many results are one run. The write-ups say which.

## Events and queries together

12,800 events arrive each second on top of 10M, while 16 clients ask questions without a pause. Ingest passes if its p99
is within 250 ms and at least 99% of the events are stored in time.

| Step | Events stored per second | Ingest p99 | |
|---|---|---|---|
| [0](step-0/README.md#reads-and-writes-together) | 240 to 260 | 58 s | Fails |
| [1](step-1/README.md#reads-and-writes-together) | 555 to 602 | 57 s | Fails |
| [2](step-2/README.md#reads-and-writes-together) | 580 | 57 s | Fails |
| [3](step-3/README.md#reads-and-writes-together) | 12,788 to 12,797 | 193 to 212 ms | Passes |
| [4](step-4/README.md#reads-and-writes-together) | 12,800 | 4 to 5 ms | Passes |
| [5](step-5/README.md#reads-and-writes-together) | 12,800 | 5 to 11 ms | Passes, also with funnels and retention among the questions |

## Events alone

The highest rate that holds for 60 seconds. The test doubles the rate each time, so the real limit is somewhere
between the rate that held and twice that.

| Step | From 1M events | From 10M events |
|---|---|---|
| [0](step-0/README.md#writes) | 25,600/s | 12,800/s or more |
| [1](step-1/README.md#writes) | 12,800/s always, 25,600/s in 5 of 7 runs | 12,800/s |
| [2](step-2/README.md#writes) | **51,200/s** | **51,200/s** |
| [3](step-3/README.md#writes) | | 25,600/s in 2 of 3 runs |
| [4](step-4/README.md#writes) | | 25,600/s in 2 of 3 runs |

"Or more" means that no higher rate was tried. Step 5 measured only the test above.

**The fastest step is not the last one.** Steps 3 and 4 gave up half of step 2's rate to survive queries. Since
step 0, commits that wait for the log to reach the disk have mattered more than the CPU, and part of why is still unknown.

## Queries alone

Median of a query that runs alone with warm caches. A query passes if its p99 is within 1 second.

| At 10M events | Step 0 | Step 1 | Step 3 |
|---|---|---|---|
| Events per day | 0.30 s | 0.16 s | 0.4 ms |
| Active users per week | **1.25 to 1.30 s, fails** | 0.18 s | 15 ms |
| Top countries | 0.30 s | 0.30 s | 0.4 ms |
| One user's latest events | 0.25 s | 0.15 s | 0.5 ms |

| At 100M events | Step 0 | Step 2 | Step 3 | Step 4 | Step 5 | Now |
|---|---|---|---|---|---|---|
| Events per day | **7.5 to 8.2 s** | **1.9 s** | 0.4 ms | 20 ms | | 18 ms |
| Active users per week | **18.0 to 18.1 s** | **2.0 s** | 149 ms | 272 ms | 413 ms | 65 ms |
| Top countries | **7.9 to 9.2 s** | **8.7 s** | 0.4 ms | 359 ms | | 55 ms |
| One user's latest events | **8.5 to 8.7 s** | 385 ms | 0.5 ms | 16 ms | | |
| Top browsers, which no step counted in advance | | **8.7 to 10.9 s** | **7.2 to 7.7 s** | 377 ms | | 80 ms |
| Funnel with 3 steps | | | | | 237 ms | 229 ms |
| Weekly retention | | | | | 566 ms | 131 ms |

Bold ones miss the limit. Empty cells have no number in the write-ups. Step 5 counts people instead of IDs, which
costs weekly users some time. "Now" is after [properties were split by name](dashboard/README.md#second-fix-split-properties-and-a-join),
and weekly users and retention have [a small table](https://github.com/aryeko/meltedfunnel/pull/34) with one row for each ID and week. Before it, they took 410 and
565 ms.

**Step 4 is slower than step 3 on the questions that step 3 counted in advance.** It was chosen for all the others,
such as top browsers.

## A whole dashboard

Six charts at the same moment, at 100M events, for one viewer, without help from the cache. The limit is 2 seconds.

| | Median | p99 |
|---|---|---|
| [First version](dashboard/README.md) | 2.65 s | 2.83 s |
| After splitting properties and fixing a join | 1.87 s | 2.00 s |

Without the cache, four viewers at once still wait about 8 s. Running fewer queries at a time finishes the board
sooner, but then the first chart comes later.
