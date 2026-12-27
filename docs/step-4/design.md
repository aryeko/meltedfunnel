# Step 4 design: columnar storage with ClickHouse

Dec 27, 2026 · Arye

Postgres keeps accepting events, a background worker copies them to ClickHouse about once a second, and every chart reads from ClickHouse. Step 3’s results at 100M events justify building it: the four queries pass easily, but a breakdown by `browser`, which is not counted in advance, takes 7.2 to 7.7 s.

## Choices

Arye decided all five on 2026-12-27: C1 to C4 as recommended, and more hardware than recommended for C5.

| # | Question | Decision | Alternative not taken | Main trade-off |
| --- | --- | --- | --- | --- |
| C1 | What result justifies building this step? | At 100M events, step 3 needs over 1 s (warm p99) for one of the four queries, or for a breakdown by a property it does not count in advance, such as `browser` | Build it anyway, as preparation for funnels | If everything passes, step 4 is dropped and the result published, as the system design says |
| C2 | How do events reach ClickHouse? | Store in Postgres, then a worker copies by transaction number | Postgres’s replication log, or writing straight to ClickHouse | One more index in Postgres, but little code and exact deduplication |
| C3 | How long does Postgres keep events? | The current week and the four before it, then drop | Keep everything in both | Saves disk, but ClickHouse then holds the only copy of older events |
| C4 | Do totals and query indexes stay in Postgres? | Remove them once ClickHouse answers all four queries correctly | Keep them as a fallback | Less work per write, but no charts while ClickHouse is down |
| C5 | What hardware does ClickHouse get? | The same as Postgres: 4 CPUs and 8 GB each | Split today’s limit, 2 CPUs and 4 GB each | Room for both, but the databases get twice the hardware of step 3. A control run separates the two effects |

## Evidence

By C1’s rule the case is proven, for one reason only: questions nobody counted in advance. Step 3 fixed the four queries by counting in advance, and that also made writes slower.

| Claim | What we have | What is missing |
| --- | --- | --- |
| Postgres is too slow for the four queries | The opposite at 10M events: queries that use totals take 0.4 to 15 ms alone, the timeline 0.5 ms (single runs) | Nothing: they pass at 100M too, see below |
| Other breakdowns are too slow | They read the events themselves. In step 2, top countries did too: 0.65 s with one client during writes at 10M, 5.6 s with 16 | Nothing: `browser` takes over 7 s at 100M |
| Counting in advance slows writes | Without queries, step 3 held 25,600 events per second in 2 of 3 runs. Step 2 held 51,200 | How much comes from totals, the timeline index and partitions separately |
| Reads and writes compete | With 16 query clients at 12,800 per second, step 3 held in 3 of 3 runs, but only by running at most four queries at once | The same with queries on another database |
| Funnels and retention will need raw events | They are step 5, and cannot be counted in advance for every combination | Any measurement. This is an argument, not evidence |

**Step 3 at 100M events**, warm medians, measured on 2026-12-27 after C1 was decided. The limit is 1 s.

| Query | Time |
| --- | --- |
| Events per day | 0.4 ms |
| Top countries | 0.4 ms |
| One user’s latest events | 0.5 ms |
| Active users per week | 149 ms |
| Breakdown by `browser`, run directly in Postgres | **7.2 to 7.7 s** |

Some of step 2’s times at 100M were too slow, because `VACUUM` had not marked the table’s pages. The `browser` time was checked and is not affected. In step 4’s own control run, with twice the hardware, it took 6.3 to 7.0 s, and 10.1 s once.

**Why not write straight to ClickHouse?** It is common, and simpler to run. Two things make it a poor fit here:

- **Small writes.** Every insert creates files that must be merged later. ClickHouse advises [large batches](https://clickhouse.com/docs/best-practices/selecting-an-insert-strategy), while a client here waits for `ok` on a single event. ClickHouse can collect small inserts itself, but then each client waits for that buffer.
- **Exact retries.** Postgres rejects a repeated `uuid` when it is written. A normal ClickHouse table has no unique key and recognises only a repeated batch.

Large systems usually put a log such as Kafka in front. Here Postgres plays that part, and the project already runs it. Kafka is worth adding only if Postgres’s write rate becomes the limit.

## How it works

```mermaid
flowchart LR
    app["App<br/>sends again if no ok arrives"] -->|event| write["Go server<br/>collects a batch"]
    write -->|batch| pg[("Postgres<br/>rejects repeated events<br/>keeps five weeks")]
    write -->|"ok, once committed"| app
    pg -->|new events| worker["Copy worker<br/>about once a second"]
    worker -->|one large insert| ch[("ClickHouse<br/>full history, by column")]
    ch -->|rows| read["Go server<br/>same API as before"]
    read -->|result| chart["Chart<br/>a second or a few behind"]
```

What `ok` promises does not change: the event is committed in Postgres. Only the charts lag.

### Finding new events without missing any

A simple counter would lose events. Transaction 7 can commit after transaction 8, so a worker that has passed 8 never sees 7. Instead:

1. Every event stores the number of the transaction that wrote it, in a new indexed column.
2. The worker asks Postgres for the oldest transaction still running, and copies only events with a lower number. Nothing new can appear below that line.
3. Before copying, it saves the batch’s number and transaction range in Postgres. A repeat after a crash therefore uses exactly the same range.
4. It inserts the batch into ClickHouse, then marks it done. Large backlogs are split into batches of up to 500,000 events.

The number stays with an event that moves out of the catch-all partition, so the move does not copy it twice.

The alternative is Postgres’s replication log, which common copy tools use. It needs no extra index, but it has three costs here: more code, a log that grows on disk while ClickHouse is down, and moved events that look new.

**Events from before the upgrade** have no transaction number. They get 0, which Postgres can add without rewriting the table, and are copied once: week by week, in fixed ranges of the table, each with its own batch number. Until that is finished, queries stay on Postgres.

### The ClickHouse table

ClickHouse stores each column separately. Weekly users, for example, needs only three of the seven columns, and the other four are never read. An index that holds the needed columns gives Postgres a similar saving, but only for the query it was built for.

```sql
CREATE TABLE events (
    project_id  UInt64,
    event       LowCardinality(String),
    timestamp   DateTime64(6, 'UTC'),
    received_at DateTime64(6, 'UTC'),
    uuid        UUID,
    distinct_id String,
    properties  String
) ENGINE = MergeTree
PARTITION BY clamp(toYYYYMM(timestamp), 202001, 203512)
ORDER BY (project_id, event, toDate32(timestamp), distinct_id, timestamp)
SETTINGS non_replicated_deduplication_window = 1000,
    fsync_after_insert = 1, fsync_part_directory = 1;
```

Claude picked these, and they are easy to change before the first run:

- **Sort key:** project, event name, day, user. Three queries, and later funnels, name an event or need every day anyway. [PostHog](https://github.com/PostHog/posthog/blob/master/posthog/models/event/sql.py) puts the day before the event name, which suits short ranges over all events.
- **Properties:** plain JSON text at first, so the timeline returns exactly what Postgres stored. A breakdown must then read all the text. ClickHouse’s `JSON` type stores each property as its own column. Add it as a second column only if a breakdown by `browser` misses 1 s.
- **Repeated batches:** each insert carries its batch number, and ClickHouse [skips a number it has already stored](https://clickhouse.com/docs/guides/developer/deduplicating-inserts-on-retries). This is off by default for this kind of table, hence the first setting. `ReplacingMergeTree`, which PostHog uses, also catches single repeated events, but only at some later merge, unless every query pays for an extra check.
- **Partitions:** by month. Wrong clocks land in the first or last one, as in PostHog, so they cannot create many.
- **Safe on disk:** ClickHouse does not wait for the disk by default. The last two settings make it wait, so a finished batch survives a power cut.
- **Version:** 26.8, the current long-term release.

## When things go wrong

**Dropping a week.** The worker locks the table, checks that no event in that week is waiting to be copied and that both databases count the same, and then drops it. An event that arrives meanwhile waits for the lock and lands in the catch-all partition.

**The timeline cannot simply move back to Postgres.** The earlier plan allowed that if ClickHouse misses 1 s. But once Postgres drops old weeks, it no longer has a user’s full history. If the timeline is too slow, the fix belongs in ClickHouse: a second, smaller index sorted by user, which it calls a projection.

| Case | What happens |
| --- | --- |
| ClickHouse is down | Events are still stored and get `ok`. Copying waits and catches up later, and no partition is dropped. Queries return an error. At 12,800 events per second, an hour adds about 14 GB to Postgres, before indexes |
| The worker crashes mid-batch | It repeats the same range with the same batch number |
| ClickHouse rejects a batch | Copying stops and the lag metric rises. No event is skipped silently |
| An event is late | The copy follows transaction numbers, not event time, so it is copied like any other |
| An event is late and its week is gone | It goes to the catch-all partition and is copied from there. The code must stop creating partitions for dropped weeks |
| The catch-all partition | Copied like any other. Events are deleted from it five weeks after they were received |
| A retry arrives after its week was dropped | It counts as a new event, so it is stored twice |
| Postgres is restored into a new database | Transaction numbers start over, so copying needs a documented restart procedure |
| A timestamp before 1900 or after 11 April 2262 | ClickHouse cannot store it, so the worker moves it to the nearest limit |

Deleting one user’s data, planned for v1.0, will have to happen in both databases. It is not part of this step.

## Runs

Two runs of step 3’s code come first, then six single runs of step 4, then two repeats of the final choice. Data, seed and machine stay the same, and every run uses a load client with 4 CPUs.

| # | Run | Code and hardware | Question |
| --- | --- | --- | --- |
| A | Runs 2 and 3 below | Step 3, Postgres with 4 CPUs and 8 GB | Does the smaller load client change step 3’s numbers? |
| B | Runs 2, 3 and 5 below | Step 3, Postgres with 8 CPUs and 16 GB | The control: how much does twice the hardware gain without ClickHouse? |
| 1 | Load 10M events through the worker, then query them | Step 4 | Are all answers right? How fast are copying and queries, and how much disk does each database use? |
| 2 | Ingest ramp from 10M, with copying on | Step 4 | What does Postgres hold without totals and query indexes? |
| 3 | Queries during writes at 10M, 12,800 per second, 4 and 16 clients | Step 4 | Does ingest hold, and how far do charts lag? |
| 4 | Ingest at 12,800 per second, with ClickHouse stopped for one minute | Step 4 | Is anything lost or doubled, and how long does catching up take? |
| 5 | Queries at 100M | Step 4, upgraded from run B’s data | Do all four queries and the `browser` breakdown pass 1 s? |
| 6 | Run 5 again with the `JSON` column | Step 4 | Only if the `browser` breakdown fails in run 5 |
| 7 | Two repeats of 2 and 3 | Step 4 | Is the result stable? |

**100M events are loaded only once.** Loading step 3’s version up to the first query took about 29 minutes. The order is:

1. Runs A and B at 10M, then run B at 100M on a fresh, empty volume. None of these needs step 4’s code.
2. Runs 1 to 4 at 10M, on a second volume, while the 100M data stays untouched.
3. Upgrade the 100M data in place and copy it to ClickHouse for run 5. This also tests the upgrade that existing users will need.
4. Run 6, if needed, adds its column inside ClickHouse, without a new load. Then the repeats.

The current volume must not be used for this. It holds step 2’s 100M events, and starting step 3’s server or loader on it would first convert all of them.

Disk is not a limit today: Docker may use up to 460 GB, and the Mac has 162 GB free, checked on 2026-12-27. The old volume holds 51 GB and can be recreated from the same seed.

**What decides.** Step 4 stays if all of these hold:

- At 12,800 events per second with 16 query clients, at least 99% are stored and ingest p99 is within 250 ms.
- All four queries, and the `browser` breakdown at 100M, have a warm p99 within 1 s.
- Without queries, ingest holds 25,600 per second in at least 2 of 3 runs, as step 3 does.
- 99% of events are visible to queries within 5 s of being received.
- Every check below passes.

If the control also passes everything at 100M, more hardware would have been enough. The write-up then says so, and Arye decides whether ClickHouse is still worth its extra parts.

### Hardware limits

The CPUs fit exactly, but the memory does not fit yet. Docker has 18 CPUs and 20 GB today, on a Mac with 36 GB.

| Container | CPUs | Memory |
| --- | --- | --- |
| Postgres | 4 | 8 GB |
| ClickHouse | 4 | 8 GB |
| Go server | 4 | 2 GB |
| Load client | 4 | 4 GB |
| Monitoring | 2 | 1.9 GB |
| **Total** | **18** | **23.9 GB** |

The control needs the same total. Docker’s memory therefore has to go up to 26 GB before run A, which leaves 10 GB for macOS. All runs in the table use that setting. Changing it restarts Docker, so nothing else may be running.

Steps 2 and 3 used a load client with 8 CPUs, which no longer fits. That is why run A repeats step 3 instead of reusing its results. If the client itself reaches its limit at high rates, the result counts as unknown, not as a failure.

ClickHouse’s defaults assume far more memory. For small servers, [its advice](https://clickhouse.com/docs/operations/tips) is a smaller cache, one thread per query and fewer internal log tables. Start with the cache and log changes, and record every setting with the results.

### Correctness check

- The 260 known answers are compared through the same API, after the worker has caught up. They cover all four queries for every project. Weekly users stay an exact count, not an estimate.
- The generator gets known answers for the `browser` breakdown too.
- After every run, both databases must hold the same number of events and the same `uuid`s, for each project and week.
- Tests cover a transaction that commits late, a crash between the insert and marking it done, a repeated batch that spans two months, a late event for a dropped week, and a drop while events arrive.

Dropping stays off during runs, because the test data is from July to September 2026 and would be dropped at once.

### What changed while building

- **Latest time:** 2262 instead of 2299, because the Go client counts in nanoseconds.
- **Sort key:** it uses `toDate32(timestamp)`. `toDate` covers only 1970 to 2149.
- **Dropping a week:** ClickHouse must have at least as many events as Postgres, not exactly as many. It can have more, because events that came before their week had a partition may already be deleted from the catch-all one.
- **Loading test data:** still one transaction. The worker copies it like events from before the upgrade, in ranges of the table, so the loader does not have to commit in parts. The server must be stopped during a load.
- **Old events in the catch-all partition** get a real transaction number instead of 0, because they can still move.
- **Breakdown values** are no longer cut at 200 characters, and numbers or nested objects may be written slightly differently than by Postgres.
- **Known answers:** 340 instead of 260, because `browser` is included.

## Predictions

Arye answered before the first run. Claude’s guesses, added afterwards and also before the first run:

- **P2:** events per day is fastest, because it reads only the sort key. Top countries is slowest, at about 1 s, because it reads all the JSON text.
- **P3:** 51,200 per second, as in step 2.
- **P4:** ClickHouse’s CPU.
- **P5:** 1 to 2 s, and not growing.
- **P6:** about 5 GB.

| # | Question | Arye’s prediction | Measured |
| --- | --- | --- | --- |
| P1 | At 100M events, which queries does step 3 still answer within 1 s, and does the `browser` breakdown pass? | “IMO all except user timeline”. Read as: `browser` passes too | All four pass, the timeline in 0.5 ms. `browser` fails, with 7.2 to 7.7 s |
| P2 | In ClickHouse at 100M, which of the four queries is fastest, and which is slowest? | “top values” is fastest, “daily events and weekly users will be similar”. No slowest named | The timeline is fastest (16 ms), just ahead of events per day (20 ms). Top countries is slowest, 359 ms |
| P3 | Without totals and query indexes, but with copying on, what rate does Postgres hold? Step 3 holds 25,600 per second, step 2 held 51,200 | “\~120K” | 25,600 per second, in 2 of 3 runs. Short disk stalls set the limit |
| P4 | With 16 query clients at 12,800 events per second, what runs out first, and in which database? | ClickHouse’s connections, “or something” else in ClickHouse. Not sure whether copying suffers when ClickHouse is busy | ClickHouse’s CPU: all 4 in use. Copying did not suffer |
| P5 | How far behind are charts at 12,800 events per second? | “1s is enough so ill go with flat”. Read as: about 1 s, and not growing | About 1 s, and not growing |
| P6 | How much disk do 100M events take in ClickHouse? In Postgres they take about 30 GB without indexes | “4GB” | 7.6 GB |
