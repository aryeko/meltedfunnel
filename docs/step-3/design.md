# Step 3 design: rollups and time partitions

Dec 27, 2026 · Arye

## Problem

Reads still starve writes, because every query counts raw events again. Step 2’s batching fixed the case that [step 1](../step-1/README.md) failed: with four query clients on 10M events, it stores 12,789 of 12,800 events per second. With 16 clients it stores only 576, and queries are slow well before that (one run).

| Median query time in step 2, while writing | 1 client | 4 clients | 16 clients |
| --- | --- | --- | --- |
| Events per day | 0.21 s | 0.51 s | 0.90 s |
| Active users per week | 0.24 s | 0.73 s | 1.9 s |
| Top countries | 0.65 s | 1.5 s | 5.6 s |
| One user’s events | 0.41 s | 0.49 s | 1.1 s |

The answers are tiny next to what is read. In the busiest project, 90 days of top countries come from about 896,000 events, but at most 2,790 daily totals hold the same answer.

The roadmap names two tools for this step:

- **Rollups** keep totals that are updated as events arrive, so a query reads totals instead of events.
- **Time partitions** split the events table by week, so a query, an index or a delete touches only the weeks it needs.

## Evidence

The case for rollups is strong. The case for partitions is weaker, because most of what they usually fix is not a problem here.

| Claim | What we have | What is missing |
| --- | --- | --- |
| Rollups would free the CPU | The starved ingest and slow queries above. No index helped top countries in step 1 | What it costs to update totals on every write |
| A weekly user list is much smaller than the events | Counted from the generator: 10M events give 1.14M user-weeks, 8.7 times fewer rows | Its size on disk |
| Partitions make the four queries faster | Nothing. They cover all 90 days, so no week can be skipped | A query on a short range |
| Partitions make the rejected `timeline` index affordable | Step 1: at 10M it wrote 3 to 4 times the log and broke ingest, probably because users land all over a large index. One week’s index is far smaller | A run with both |
| Queries fail at 100M events | Without indexes all four took 7 to 18 s | The same with indexes. Step 1 skipped it |

The write baseline is step 2’s batching with its unique `uuid` index. With 10M events stored, it held 51,200 events per second in both runs, the same as without the index. Asked for 102,400, it stored about 84,600 per second, against 90,900 without the index (one run). An earlier result that the index halves the held rate came from unrealistic uuids and no longer counts.

## Decisions

Arye chose the recommended option for C1 to C4 on 2026-12-27 (“ok keep it as is”).

| # | Question | Recommendation | Alternative | Why |
| --- | --- | --- | --- | --- |
| C1 | Rollups, partitions or both? | Both, in separate commits. Rollups first. Partitions stay only if a run shows a gain | Partitions first, as in the roadmap’s wording | Rollups address the failure we measured |
| C2 | When are totals updated? | In the same transaction as the events | A background job every minute | Always exact, and late events need no special case. The risk: writers wait for each other on popular totals |
| C3 | How are weekly users counted? | One row per user and week, exact | HyperLogLog, a small sketch that can be merged but only estimates | Exact fits the current checks. The catch: a month still needs the user lists of its weeks |
| C4 | How do retries stay deduplicated with partitions? | Unique on `(project_id, uuid, timestamp)` | A separate table of recent uuids | Costs no extra table. It relies on a retry sending the same timestamp, as a resent request does |

Two more came up during the runs. Arye agreed to both on 2026-12-27 (“yes for both choises from step 3”):

- **C5: add the `timeline` index for good.** With partitions it no longer breaks ingest, and one user’s events take 0.5 ms instead of 145.
- **C6: run at most four queries at once.** Without a limit, 16 query clients take all of Postgres’s CPU, however fast each query is.

Claude picked these smaller ones, and they are easy to change:

- **Partition size:** a week, Monday to Sunday in UTC, like the weekly users query. 90 days are 13 partitions.
- **Pre-counted property:** only `country`. Any other breakdown still reads the events.
- **Odd timestamps:** events before 2020 or more than a week ahead share one default partition, so none is lost and a wrong clock cannot create thousands of partitions. An early event moves to its own week once that week gets a partition.

## How it works

Two small tables sit next to the events:

| Table | One row per | Answers |
| --- | --- | --- |
| `daily_counts` | project, event name, day, country | Events per day, top countries |
| `weekly_users` | project, week, user | Active users per week |

A batch is stored in one transaction, after creating the partition of any week that has none yet:

1. Insert the events. Postgres skips those already stored and returns the rest.
2. Add only the returned events to the totals, always in the same order, so two writers cannot deadlock.
3. Commit. Events and totals become visible together, or not at all.

Popular totals are updated last, so they stay locked for the shortest time. If writers still wait for each other, the next step is one copy of each total per writer, added up when reading.

**Weeks cut short by the date range** cannot use `weekly_users`, because a row does not say on which day the user was active. The query reads the events for those, at most two weeks, and the totals for the rest.

**One user’s latest events** gains nothing from totals. It is what the `timeline` index was for.

## Runs

Seven single runs, then two repeats of the final choice. Same machine, data, seed and failure rule as before. The baseline is step 2’s final code, reusing its own runs where they match.

| # | Run | Code | Question |
| --- | --- | --- | --- |
| 1 | Queries at 100M | Step 2 | Which queries fail with indexes? This is the break |
| 2 | Queries at 10M | Rollups | How much faster is each query? |
| 3 | Ingest ramp from 10M | Rollups | What do the totals cost writes? |
| 4 | Queries during writes at 10M | Rollups | Does ingest hold with 16 clients, and are queries faster? |
| 5 | Ingest from 10M, with `timeline` | Rollups | Does the index still break ingest after batching? |
| 6 | The same | Rollups and partitions | Do partitions fix that? |
| 7 | Queries at 100M | The final choice | Do all four pass now? |
| 8 | Two repeats of 3 and 4 | The final choice | Is the result stable? |

Runs 1 and 7 come last. Each loads 100M events with three or more indexes, which nobody has timed yet.

**What decides:**

- Rollups stay if, at 12,800 events per second with 16 query clients, ingest holds and the three queries that use totals have a p99 under 1 s. They must also still hold at least 25,600 without queries, half of step 2’s rate. This rule was set on 2026-12-27, after step 2’s result and before any rollup run.
- Partitions stay if run 6 holds a rate that run 5 does not. Otherwise they wait until old data has to be deleted, which is their other use.

**A catch in run 6:** the benchmark sends events with the current time, so they land in a new, empty week. That flatters partitions at first. At 12,800 per second the week holds 770,000 events after a minute, as many as an average week of the 10M dataset, so the end of the run counts more than its start.

**Waiting for locks:** every run records two things about writers that need the same total. One is how long adding to `daily_counts` takes per batch, the other how many database sessions are waiting for a lock, sampled each second. If that wait is large in run 3, one extra run with a single writer shows what it costs, because a single writer has nobody to wait for.

**Added during step 3:** queries during writes at 51,200 events per second, on step 2’s code and then on rollups. Arye expects ingest with four clients to return to about 50,000, and a run at 12,800 cannot show that. After run 6, the query limit got its own runs at both rates, and one diagnostic run turned off parallel queries.

## Predictions

Arye answered on 2026-12-27, before the first run. Claude’s own guesses, below the table, were added after that.

| # | Question | Arye’s prediction | Measured |
| --- | --- | --- | --- |
| P1 | With rollups and four query clients on 10M events, how many events per second are stored? Step 1 managed 6,100 to 6,600 of 12,800. Step 2, measured after this was asked, stores 12,789 | “i’d say it gos back to 50k”. Read as: all 12,800 are stored, and ingest is back to what it holds without queries | All 12,800 stored. At 51,200/s only 27,186, so not back to 50,000 (1 run each) |
| P2 | Without queries, does updating totals raise, lower or not change the rate that holds? What runs out first? | “without queris it stay the same I think, read is not locking the row so it is affected only by writes”. Replaces an earlier “raise”, after misreading the question. No answer on what runs out first | Lower: 25,600 held instead of 51,200, where p99 just missed (253 ms). Writers do wait for locks, but the first limit was not isolated |
| P3 | Which of the four queries gains most from rollups, and which least? | “if user timeline gets no rolluop the winner is events per day query”. Least: the user timeline | Top countries, about 790 times faster, then events per day, about 400 times. The user timeline gains nothing |
| P4 | Do weekly partitions change the four 90-day queries? In which direction? | “ill go with faster” | No change, except weekly users: 15 ms instead of 12 |
| P5 | With partitions, does ingest hold 12,800 with the `timeline` index at 10M? | “it should as there will be small index to update and not huge” | Yes, it holds up to 25,600. Without partitions not even 6,400 holds |
| P6 | With indexes but no rollups, which queries take over 1 s at 100M events? | “probably top countries first to break 1s” | All but the user timeline (385 ms). Top countries is slowest, 8.7 s, then weekly users, 2.0 s, and events per day, 1.9 s. Which one crosses 1 s first was not measured |

**Claude’s predictions**, guesses made before any run:

- **P1:** all 12,800 are stored.
- **P2:** lower. It holds 25,600 but not 51,200, and waiting for locks on popular totals is the first limit.
- **P3:** top countries gains most, because it is the slowest today and `country` is counted in advance. The user timeline gains nothing.
- **P4:** the same, or slightly slower, because every query still reads all the weeks.
- **P5:** yes, it holds 12,800.
- **P6:** all four, because the data no longer fits in memory. Top countries is the slowest.

## Results

With 16 query clients on 10M events, ingest holds 12,800 events per second in three of three runs. Step 2 stored 576. The [write-up](README.md) has the tables, commands and reports.

| Version | Held without queries | Stored of 12,800/s with 16 query clients |
| --- | --- | --- |
| Step 2 | 51,200/s, 2 of 2 runs | 576/s |
| Rollups | 25,600/s | 2,171/s |
| Rollups and `timeline` | Nothing, not even 6,400/s | 5,142/s |
| Rollups, `timeline` and partitions | 25,600/s | 5,646/s |
| The same with the query limit | 25,600/s in 1 of 2 runs, 12,800/s in the other | 12,788 to 12,797/s, 3 of 3 |

- **Rollups stay.** Alone they fail the rule, because 16 clients still starve ingest. With the query limit all three parts pass, except that 25,600/s just missed in one run.
- **Partitions stay.** With `timeline`, 25,600/s holds with them and nothing holds without.
- **The price:** ingest without queries holds half of what step 2 did.
- **At 100M events** (runs 1 and 7), three of the four queries fail in step 2, at 1.9 to 8.7 s. In the final version all pass, and the slowest takes 149 ms.
