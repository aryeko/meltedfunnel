# Step 1 design: indexes

Dec 26, 2026 · Arye

Step 1 measures what each index gains for reads and costs for writes, then keeps only those worth their cost. It follows the [system design](../system-design.md). The step 0 query plans at 10M events justify the step.

## Outcome

Step 1 is done, and the server creates two indexes: `trend` and `unique_users_sorted`. The [write-up](README.md) has every number.

- **Reads:** at 10M events weekly users takes 0.18 s instead of 1.23 s, and no query fails.
- **Writes:** 12,800 events per second held in every run from 1M and from 10M events.
- **Rejected:** `timeline` broke decision I2 at 10M events, and `unique_users` made weekly users slower than no index.

The rest of this page is the plan as it was before the runs.

## Problem

The events table has no index, so Postgres has to read all of it to answer any query. The step 0 plans at 10M events confirm it: each query reads the whole table and throws most of it away.

| Query | Rows thrown away | Warm median at 1M | Warm median at 10M |
| --- | --- | --- | --- |
| Q1 trend | 91% | 33 ms | 299 to 305 ms |
| Q2 unique users | 72% | 128 to 130 ms | 1,253 to 1,296 ms |
| Q3 breakdown | 91% | 29 ms | 300 to 303 ms |
| Q4 timeline | 99.7% | 24 ms | 245 to 248 ms |

Only unique users fails the 1 s limit at 10M. In its saved plan, reading the table is done after about 0.33 s of 1.45 s. Most of the rest is sorting users and counting them, so an index that only narrows the read cannot remove most of the time.

## Decisions

Arye agreed all three recommendations on December 26, 2026.

| # | Question | Recommendation | Alternative | Why |
| --- | --- | --- | --- | --- |
| I1 | How are indexes compared? | No index, each candidate alone, then the chosen set | Only before and after with all of them | It shows which index costs what. It needs more runs. |
| I2 | What may an index cost? | The chosen set must keep at least half of step 0’s held rate: 12,800 events per second | No limit, or a stricter one | The ramp doubles its rate, so half is the smallest drop it can show. That is still 22 times the 579 per second peak estimated for 100,000 daily users. |
| I3 | Are indexes built before or after the test data is loaded? | Before | After, which loads faster | Real indexes grow by inserts. One built afterwards is packed tighter, so its size would look too good. |

## Candidates

| Name | Index on events | Meant for |
| --- | --- | --- |
| trend | `(project_id, event, timestamp)` | Q1 trend and Q3 breakdown |
| unique_users | `(project_id, timestamp) INCLUDE (distinct_id)` | Q2 unique users, narrower read |
| timeline | `(project_id, distinct_id, timestamp, uuid)` | Q4 user timeline |

Columns compared with equals come first and the time range comes after them, so each query reads one continuous part of its index.

**A fourth candidate, added after the step 0 plans:** `unique_users_sorted` on `(project_id, date_trunc('week', timestamp, 'UTC'), distinct_id, timestamp)`. It stores users already sorted within each week, and a functional test confirmed that Postgres then skips the sort. The catch is that it serves only weekly counts. It competes with `unique_users`, and at most one of the two is kept. The predictions below were made before it was added.

Two options are left out for now:

- **An index on country.** Q3 can break down by any property, and this would serve only one.
- **BRIN on timestamp.** It is tiny, but it narrows only by time, and the measured queries cover the full 90 days.

Deduplication by uuid stays in step 2, so no unique index is added here.

## Runs

Same machine, data, seed and client in Docker as step 0. Each run happens three times.

1. **Queries**, for each index set, at the sizes measured in step 0.
2. **Short ingest ramp**, for each index set and for no index: 6,400, 12,800, 25,600 and 51,200 events per second, one event per request. A set that fails at 6,400 is run again from a lower rate, together with a no-index run from that same rate.
3. **Mixed**, with the chosen set only, at the rate used in step 0.

The short ramp has 4 stages where step 0 had 10, so it is compared only with other short ramps. The skipped stages would also have added events to the table. The chosen set gets the full step 0 ramp once it is in the schema.

The failure rules do not change: ingest p99 over 250 ms, or warm query p99 over 1 s.

## Predictions

Both sets were given on December 26, 2026, before any step 1 run. Arye’s came first and are quoted as written.

| # | Question | Arye’s prediction | Claude’s prediction | Measured |
| --- | --- | --- | --- | --- |
| P1 | Which of the four queries gains the most from its index, and which the least? Why? | most is user timeline because filtering and ordering both covered by the index. least is top countries as it counts buy unindexed property (eg country) after filtering | The same two. The timeline can stop after 101 rows. The breakdown still has to fetch each matching row from the table for its country, and those rows are spread over most of it. | Both right about each query’s best index: at 10M the timeline fell from 230 ms to 0.3 ms, and the breakdown gained nothing. In the chosen set, without the timeline index, weekly users gains most (6.8 times faster). |
| P2 | What rate does ingest hold with all three indexes, against 25,600 without any? What runs out first? | not sure how index update compared to db write - depends on the index type we use, btree will cost more than hash i think - but still not sure how to compare it to write, is it another write? or its an update to another table? (the index) is it adding another record to the WAL? if yes the tpt will drop by 4 | It holds 12,800 and fails at 25,600. Each insert writes more WAL, but one commit still needs only one flush, so the drop is well under 4 times. The wait for the WAL flush runs out first, as in step 0. | The chosen two always held 12,800, and held 25,600 in 5 of 7 runs. The top rate dropped by about 7%, not 4 times. The WAL flush is still the limit. With all three, 12,800 failed at 10M events. |
| P3 | Which single index costs ingest the most? | user timeline as it has most variance i think | The same. New entries land all over that index, while the other two mostly grow at a few places. | Timeline, as both said. It is the only one that broke 12,800 events per second at 10M events. |
| P4 | How big are the three indexes together, compared with the table? | its like 10 more fields (3, 3, and 4) - I think each index is like another table behind the scenes, is it? - so back to the Q, the table has 7 fields but 1 is jsonb so the table will still be potentially bigger | Not a prediction: Claude had already seen the sizes in a 300,000-event functional test, where the indexes took 250 bytes per event and the table 302. | The table is bigger, as Arye said: 303 bytes per event, against 268 for all three and 168 for the chosen two. |
| P5 | Which query still fails first as the data grows? | I think top values as it has filtering by prop with no index | Unique users. It reads every event of the project, about three times as many as the breakdown, and has to sort them to count distinct users. | Not reached: with the chosen two, no query fails at 10M, and 100M was not run. The breakdown is the slowest at 10M, at 0.30 s. |

## Build order

1. The benchmark can run with any set of candidates. The server creates none, so a run without them matches step 0.
2. After step 0 is tagged `step-0`: merge and run.
3. The chosen indexes move into the schema, the runs are repeated from a clean checkout, and the write-up is published.
4. An annotated `step-1` tag describes the stage.
