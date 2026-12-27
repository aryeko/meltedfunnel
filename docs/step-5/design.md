# Step 5 design: funnels, retention and identity

Dec 27, 2026 · Arye

Step 5 adds the last three questions: where people drop off, whether they return, and which IDs belong to the same person. ClickHouse can answer all three from the raw events. The hard part is identity, because a login changes who past events belong to.

## Choices

Arye decided all five on 2026-12-27, as recommended.

| # | Question | Decision | Alternative not taken | Main trade-off |
| --- | --- | --- | --- | --- |
| C1 | How do past events move to the merged person? | Keep a small table of links and apply it in each query | Store the person on every event, and rewrite old events after a merge | Merges are cheap and history stays untouched, but every query that counts people does extra work |
| C2 | Which IDs may be merged? | PostHog’s rule: an anonymous ID joins a known user, two known users never merge | Merge whatever the app sends | Safe on shared computers, but a wrong merge or a changed user ID needs a separate fix |
| C3 | What counts as completing a funnel? | Steps in order, other events allowed between them, every step inside the date range | Later steps may fall after the date range | Matches PostHog, but people who start near the end of the range look like drop-offs |
| C4 | Who is in a retention cohort? | People whose first signup ever was in that week | Everyone who signed up that week, even if not for the first time | Answers “do new users stay?”, but must look at all history |
| C5 | Which test data? | Reuse the 100M events and add logins that link existing IDs | A new generator where people browse, sign up and slowly leave | Comparable with step 4 and no reload, but the retention chart will look flat |

## Why identity is the hard part

People browse before they log in, so their first events carry a random ID. The login says that both IDs are the same person, and that has to apply to events already stored.

```mermaid
flowchart LR
    subgraph before["Without the merge: two people, a wrong funnel"]
        a1["anon-7<br/>views a page"] -.- x1["leaves?"]
        a2["dan<br/>signs up"] --> x2["buys, but never visited?"]
    end
    subgraph after["With the merge: one buyer"]
        b1["dan<br/>views a page"] --> b2["signs up"] --> b3["buys"]
    end
    before -->|"$identify: anon-7 is dan"| after
```

Without the merge the funnel is wrong twice: one visitor who left, and one buyer who never visited. Weekly users and retention count two people as well.

## C1: three ways to merge

| | A: links in each query | B: rewrite events | C: both, as PostHog |
| --- | --- | --- | --- |
| A login writes | One small row | Every past event of that ID | One small row, and events later in bulk |
| A query reads | Events, joined to the links | Events only | Events, joined to the few newest links |
| Cost grows with | Links, in every query | Logins and the events behind them | Little, but there is the most to build |

This step builds A. It is the simplest version that can work, and the runs show whether its cost matters.

- **Why not B:** a ClickHouse update [rewrites every file that holds a matching row](https://clickhouse.com/docs/guides/developer/mutations), and logins never stop. Its newer lightweight updates are faster, but add work to each query until files are merged.
- **Why not C right away:** PostHog [runs it](https://posthog.com/handbook/engineering/person-processing), so it is proven at a far larger scale. Here nothing has shown the need yet. Moving from A to C later keeps the link table and adds one column.
- **A bonus of A:** events that arrive after the login, but still carry the anonymous ID, are counted correctly without extra code.

## C2 to C5: what the answers mean

**C2, who may be merged.** The app sends `$identify` with the known ID and, in `$anon_distinct_id`, the anonymous one. PostHog [refuses the merge](https://posthog.com/docs/product-analytics/identify) if the second ID already belongs to a known user. That matters on a shared computer: Ann logs in, then Bob logs in with the same leftover ID. Without the rule, Ann and Bob become one person for good. IDs such as `null`, `undefined` and `guest` are refused too, because one app bug would merge thousands of people. The event itself is always stored.

**C3, funnels.** A person counts once, at the furthest step they reached. The time limit runs from the first step; the PRD’s example uses 7 days. [PostHog](https://posthog.com/docs/product-analytics/funnels) also applies the date range to every step, so a purchase after the last day does not count. Its strict mode, where nothing may happen between two steps, can come later.

**C4, retention.** Each row is a week of first signups, and each column shows how many of those people did anything in a later week. This is PostHog’s [“first ever occurrence”](https://posthog.com/docs/product-analytics/retention.md). Weeks start on Monday, in UTC, as in the weekly users query. A last week that the date range cuts short is left out.

**C5, test data.** Three in ten IDs get one `$identify` event that links them to another user of the same project. A few more logins try to link a known user, and must be refused. They come after the last day of the dataset, so they change only who its events belong to. This keeps the 100M events of step 4 and their known answers. It cannot show a realistic retention curve.

## How it works

Accepting events does not change: a login is one more event, and charts see the merge about a second later.

```mermaid
flowchart LR
    app["App"] -->|"$identify"| pg[("Postgres<br/>events")]
    pg -->|new events| worker["Copy worker<br/>one at a time"]
    worker -->|"1. events"| ch[("ClickHouse")]
    worker -->|"2. applies the merge rule"| links[("Postgres<br/>person_links")]
    links -->|"3. changed links"| ch
    ch -->|"events joined to links"| chart["Funnel, retention,<br/>weekly users"]
```

- The worker is the only writer of links, so two merges can never collide.
- It applies a batch’s logins in the transaction that marks the batch as copied. Each change gets a version, and links newer than the last version sent go to ClickHouse. A crash repeats the same links instead of losing them.
- Logins stored before the upgrade are applied once, in time order. They are read from ClickHouse, because Postgres may have dropped them.

### The funnel query

ClickHouse has a function for this, [`windowFunnel`](https://clickhouse.com/docs/sql-reference/aggregate-functions/parametric-functions#windowfunnel). It collects each person’s matching events, sorts them by time and returns the furthest step.

```sql
SELECT level, count() FROM (
    SELECT windowFunnel(604800000000)( -- 7 days, in microseconds
        micros, event = 'page_viewed', event = 'signed_up', event = 'order_completed') AS level
    FROM events_with_person -- stands for the events joined to the links
    WHERE event IN ('page_viewed', 'signed_up', 'order_completed') -- plus project and dates
    GROUP BY person
) GROUP BY level
```

- **One event can count as two steps.** For “viewed a page, then viewed a page”, a single view returns 2 of 2. Such a funnel gets one row for each step that an event can be, ordered so that an event can only follow others. The next section says why the function’s own fix was dropped.
- **It rejects our time type.** The time is passed as a whole number of microseconds.

### What changed while building

The first version used `windowFunnel`’s mode `strict_once`, which also keeps one event from counting twice. The first run at 10M events stopped it: a funnel over the 10 most common events hit the memory limit of 1.5 GB in 8 of 20 projects, and in 13 with logins. With 5 steps the most was 0.1 GB. [The code](https://github.com/ClickHouse/ClickHouse/blob/26.8/src/AggregateFunctions/AggregateFunctionWindowFunnel.cpp) explains it: both modes first collect a person’s matching events. Then `strict_once` lists every combination of them that could still complete the funnel, so one busy person is enough, while the default mode goes through them once and keeps one time per step.

### The retention query

One pass over the project’s events finds each person’s first signup week and the list of weeks they were active. A second step counts people per pair of weeks. The first signup can be older than the chart, so signups are read from all of history.

### Smaller decisions

- **API:** PostHog’s `FunnelsQuery` with 2 to 10 steps, and `RetentionQuery` by week. Unsupported fields return `400`, as before.
- **Weekly users** counts people instead of IDs from now on.
- **The timeline** still accepts one ID, and gains PostHog’s `personId` to show everything a person did.
- **`$create_alias`** follows the same rule as `$identify`. `$merge_dangerously`, which skips the rule, is stored but does nothing.
- **Memory:** each query gets a limit (`QUERY_MEMORY_MB`), so that a heavy one fails instead of stopping ClickHouse.
- **While an upgrade from step 3 copies old events,** Postgres answers queries. It cannot answer funnels, retention or `personId`, so these return `503` until the copy is done.
- **Not included:** time between steps, breakdowns inside a funnel, daily or monthly retention, and undoing a merge.

### When things go wrong

| Case | What happens |
| --- | --- |
| A login arrives before the anonymous events | Those events count for the right person as soon as they are copied |
| Two logins claim the same anonymous ID | The first one stored wins, the second is refused, logged and counted in `mf_logins_total` |
| ClickHouse is down | Logins are stored like all events. Links catch up with the copy |
| The links in ClickHouse are lost | They are copied again from Postgres when the server starts |
| An app merged the wrong people | The events still have their original IDs, so removing a link would undo it. No tool for that yet |

## Runs

Funnels and retention run first without any links, then with them. The difference is the price of identity.

| # | Run | Question |
| --- | --- | --- |
| 1 | All queries at 10M, without and with links | Are all answers right? |
| 2 | Funnel, retention and weekly users at 100M, no links | How slow are they, and how much memory do they use? |
| 3 | The same after adding the links | What does identity cost, and how long do the merges take to apply? |
| 4 | 12,800 events per second at 10M, with 4 and 16 clients that also ask for funnels and retention | Does ingest hold, and do heavy queries slow the quick ones? |
| 5 | Funnels at 100M with more and more common steps, then four at once | What breaks first, time or memory? |
| 6 | Run 3 again with the person stored on each event | Only if links make a query miss the limit |
| 7 | Two repeats of run 4 | Is the result stable? |

The largest project has about 27.8M of the 100M events and 278,000 IDs. The funnel needs 11.1M of its rows, weekly users and retention 27.8M. These are calculated from the generator’s weights, not measured.

**What decides**

- Funnel, retention and weekly users, with links at 100M, have a warm p99 within 1 s.
- At 12,800 events per second with 16 query clients, at least 99% are stored and ingest p99 is within 250 ms.
- Every answer matches the one the generator worked out by itself.
- A query that needs too much memory fails alone, with a clear error. ClickHouse keeps running.

If a query passes in run 2 and fails in run 3, the links are the cause, and run 6 tries the other way. If it already fails in run 2, the query or the sort key is the cause, and that gets fixed first.

Hardware stays as in step 4: 4 CPUs and 8 GB each for Postgres and ClickHouse, and 26 GB for Docker.

## Predictions

Arye’s were given while the runs were going, without having seen a result for the question. Claude’s came after the 10M results and before any at 100M, so it has none for P5.

| # | Question | Arye | Claude |
| --- | --- | --- | --- |
| P1 | At 100M events without links, how long do the funnel and retention take, and which is slower? | Up to 50 ms | Funnel 250 ms, retention 500 ms |
| P2 | How much slower do links make weekly users? | Hardly | Hardly, up to 20% |
| P3 | How much memory does the three-step funnel need at 100M? | A few hundred MB. First about 25 MB, after wrong directions from Claude | About 400 MB |
| P4 | As funnels grow and run four at once, what gives out first: the 1 s limit or memory? | Latency | Latency |
| P5 | With 16 query clients at 12,800 events per second, does ingest hold, and what happens to the quick queries? | It holds. A quick query takes up to 60 s | |
