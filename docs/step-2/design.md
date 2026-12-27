# Step 2 design: batching and deduplication

Dec 26, 2026 · Arye

Step 2 commits many events in one transaction and stores a retried event only once. `ok` keeps its step 0 meaning: the event is committed. It follows the [system design](../system-design.md) and builds on [step 1](../step-1/design.md).

## Problem

Step 0 commits every event on its own. It held 25,600 events per second and failed at 51,200, whether a request carried 1, 10 or 100 events. In overload all 16 database connections were busy, mostly waiting for the write-ahead log (WAL) flush that each commit needs, while the server and Postgres each used about 2.2 of 4 cores.

Two gaps remain from step 0:

- **The true limit is not known.** It could be the pool of 16 connections or the flush itself. The diagnosis runs below separate them.
- **A retry is stored twice.** If a connection breaks during a commit, the client is told to retry an event that may already be stored.

The largest load estimated in step 0 was a peak of 579 events per second for 100,000 daily users, so step 2 is about cost per event and safe retries, not about a load a small team would reach.

## Decisions

**Arye agreed B1, B2, B3 and B6 on December 26, 2026.** Claude chose B4, B5 and B7 overnight. They are easy to change, and Arye has not reviewed them yet.

| # | Question | Choice | Alternative | Why |
| --- | --- | --- | --- | --- |
| B1 | When does the server answer `ok`? | After the batch commits | Once queued | No acknowledged event can be lost. Answering early would only save a few milliseconds of a 250 ms limit. |
| B2 | What is batched? | Events from all requests together | Only the events of one request | Most requests carry one event, so batching inside a request would not help them. |
| B3 | How long does a batch wait to fill? | Up to 10 ms from its first event, or until it is full | No wait: a free writer takes whatever is queued | Larger batches mean fewer commits. The cost is latency, so no wait is measured too. |
| B4 | Which queue? | A bounded one in the server’s memory. When it is full, requests wait | Kafka, Redis or a Postgres queue table | With B1, a queue that survives a crash protects nothing extra. No benchmark shows a need for one. |
| B5 | How many writers, and how large a batch? | 4 writers, up to 1,000 events | 1 or 16 writers | A starting guess. 1, 4 and 16 are measured. |
| B6 | How are retries deduplicated? | A unique index on `(project_id, uuid)`; the first copy wins | Remove duplicates when querying, or remember recent UUIDs | It is exact and needs no change to the queries. Its cost is measured on its own. |
| B7 | What if one event in a batch cannot be stored? | Split the batch in halves until the bad event is alone | Reject the whole batch | One client’s bad event must not fail other clients’ events. |

**A catch in B3 for the benchmark:** it keeps at most 256 requests open. If each waits 10 ms, that allows at most 25,600 requests per second, however fast the server is. The wait is therefore measured with 256 connections and with more.

**A catch in B6 for step 3:** if the table is partitioned by time, Postgres needs the partition column in every unique index. The same `uuid` with a different `timestamp` would then no longer count as a duplicate.

## How a write works

1. The handler checks the events, puts the valid ones in the queue and waits.
2. A free writer takes everything already queued, then waits for more until the first event is 10 ms old or the batch has 1,000.
3. It sorts them by project and UUID, so two writers can never lock the same events in opposite orders.
4. It inserts them with one statement and one commit. Events whose UUID is already stored are skipped.
5. Each handler answers when all of its events are done.

An event that was already stored also gets `ok`, because it is stored. Events of one request can land in different batches, so part of a request can be stored without the rest, as in step 0. If a client disconnects, its queued events are still written.

## Runs

Same machine, data, seed and failure rule as steps 0 and 1. Each run happens three times. Batching and deduplication are separate commits, so each is measured alone.

| Run | Code | Question |
| --- | --- | --- |
| Diagnosis | Step 1, with 64 connections, and separately with `synchronous_commit` off | Is the limit the pool or the flush? |
| Baseline | Step 1 | What do 1, 10 and 100 events per request hold with the chosen indexes? |
| Batching | Batching only | What does batching gain? |
| Wait | Batching only, waiting 0 and 10 ms, with 256 connections and with more | Is waiting for a fuller batch worth it? |
| Writers | Batching only, with 1, 4 and 16 writers | How many writers are worth having? |
| Deduplication | Batching and the unique index | What does the index cost? |
| Retries | Batching and the unique index, with some events sent again | Is every event stored exactly once? |
| Mixed | Step 1, and the final code | Do reads and writes hurt each other less? |

Turning `synchronous_commit` off is only a diagnosis. It can lose acknowledged events in a crash, so it is not a candidate fix.

## Predictions

All were given on December 26, 2026, before any step 2 benchmark. Arye’s are quoted as written. Claude wrote P1 to P5 for a design without a wait, before Arye chose one, and P6 after that.

| # | Question | Arye’s prediction | Claude’s prediction | Measured |
| --- | --- | --- | --- | --- |
| P1 | What rate holds with one event per request, and what runs out first? | “25K/s RPs before, if we use 10 ms for batch I’d say almost \* 10 ~ 200-250K (sorry, forgot the indicies so ~ 12K\*10)”. What runs out: “the WAL log gets huge so we are limited by the disk now I think?” | It holds 51,200 and fails at 102,400. The server’s CPU runs out first, on HTTP and JSON. | 51,200/s held, 3 of 3. The WAL flush runs out, not a CPU |
| P2 | And with 100 events per request? | From step 0: “go up” | It holds 102,400 and fails at 204,800. Postgres CPU runs out first. | 51,200/s held (1 run); 102,400/s missed on p99, 322 ms |
| P3 | Is step 0’s limit the pool or the flush? | Not asked | The pool. With 64 connections more commits share each flush, so the overload rate rises by at least a third. | Not measured |
| P4 | How much of the gain does the unique index cost? | “this will cost significantly more than the others as it has high variance - not sure how to quantitize, can you guide me here?” Revised the same evening: “so extra uuid is 10% of the event - maybe 10 %?” | The held rate stays the same. The rate reached in overload falls by 15 to 25%. | No held rate. 7% of the peak at 10M events, 16% at 1M (1 run) |
| P5 | Does p99 at low load get better or worse? | “p99 of what? request? if so, less since we commit to the queue and not to the db each individual request will be faster (I think)”. This assumed `ok` once queued, which is not what B1 does. Revised the same evening: “if we wait for the batch to fill ofc it will get worse” | About the same, within 1 ms, without a wait. | Within 0.3 ms without a wait (1 run) |
| P6 | What does the 10 ms wait change? | See P1 | With 256 connections and one event per request, it holds only 12,800. p99 at low load rises by about 10 ms. | 12,800/s held, 3 of 3. p99 at 6,400/s rose from 0.6 to 10.6 ms |

## Results

**Batching doubles the held rate at 1M events and quadruples it at 10M**, with one event per request and 256 connections. The full [write-up](README.md) has the commands and every report.

| Held rate | 1M events | 10M events |
| --- | --- | --- |
| Before (step 1) | 25,600/s, 3 of 3 runs | 12,800/s, 1 run |
| Batching, 10 ms wait | 12,800/s, 3 of 3 | Not measured |
| Batching, no wait | 51,200/s, 3 of 3 | 51,200/s, 1 run |
| Batching, no wait, unique index | 51,200/s, 3 of 3 | 51,200/s, 2 of 2 |

- **B3 changed:** there is no added wait by default. Arye agreed on December 27, 2026, after seeing these results.
- **What limits it:** commits wait for the WAL flush, in short stalls. With `synchronous_commit` off, 102,400/s held in 2 of 2 runs. What blocks the flush is only partly known.
- **Reads and writes together:** at 12,800/s on 10M events, four query clients no longer cut ingest in half (1 run). Sixteen still almost stop it.
- **Not measured:** 1 and 16 writers, 64 database connections, and larger requests before batching. The remaining runs were cut to move on to step 3.
