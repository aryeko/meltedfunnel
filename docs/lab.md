# The lab: break it yourself

Replay how meltedfunnel learned to scale, one step at a time. Each step takes about four minutes to run and
follows the same order: **guess, run, look, then open the answer.** Write your guess down first. Most of
the lessons in this project came from guesses that were wrong.

## Before you start

You need Docker with **4 CPUs and 8 GB of memory**, about 10 GB of free disk, `git` and `make`. Go isn't needed.
If meltedfunnel is running, stop it with `make down`, because the lab uses the same ports.

```bash
make lab STEP=0
```

This puts the code of that step in a folder of its own, `bench/out/lab/step-0`, starts it with monitoring, loads a
million events and checks the answers. Then it runs the same three tests as for every other step:

| Test | The question behind it |
|---|---|
| Each query alone, 100 times | How much work is one answer? |
| 3,200 events per second while 0, 1, 4 and 16 clients ask questions without a pause | Do reads and writes hurt each other? |
| Twice as many events per second every 15 seconds | What gives out first? |

Four questions are the same in every step: events per day (`trend` in the output), active users per week
(`unique_users`), top countries (`breakdown`) and one user's latest events (`timeline`).

The step keeps running afterwards, so you can look around in [Grafana](http://localhost:3000/d/meltedfunnel-run)
and in the database:

```bash
docker exec -it meltedfunnel-lab-postgres-1 psql -U meltedfunnel
```

`make lab-compare` puts all steps that you ran side by side. `make lab-down` removes the lab's containers and data.

**Your numbers will differ from the write-ups.** Those use 10 to 100 times more events, a rate four times
as high and a faster machine. Look at what changes from one step to the next. If 3,200 events per second is
too easy for your machine, use `RATE=12800` in every step. `EVENTS=10000000` shows more too, but takes longer
and needs more disk.

This is what `make lab-compare` showed on a small cloud machine with 4 CPUs and 15 GB of memory, after one run of each step:

| | Events per day | Weekly users | Top countries | One user | Stored with 16 clients | Ingest p99 | Rate held |
|---|---|---|---|---|---|---|---|
| Step 0 | 63 ms | 242 ms | 67 ms | 53 ms | 1,142 of 3,200/s | 9.6 s | 12,800/s |
| Step 1 | 27 ms | 33 ms | 119 ms | 4.3 ms | 1,893 of 3,200/s | 6.1 s | 6,400/s |
| Step 2 | 27 ms | 33 ms | 111 ms | 4.2 ms | 3,104 of 3,200/s | 465 ms | 25,600/s |
| Step 3 | 0.9 ms | 5.1 ms | 0.9 ms | 1.4 ms | 3,198 of 3,200/s | 58 ms | 12,800/s |
| Step 4 | 6.1 ms | 11 ms | 16 ms | 8.3 ms | 3,199 of 3,200/s | 21 ms | 25,600/s |
| Step 5 | 6.2 ms | 16 ms | 17 ms | 9.2 ms | 3,200 of 3,200/s | 21 ms | 6,400/s |

A single run can be unlucky: one short stall is enough to fail a stage, and that is how step 5 ended at 6,400 here.

## Step 0: one table

Every event is one `INSERT` and one commit, into a [table without any index](https://github.com/aryeko/meltedfunnel/blob/step-0/internal/postgres/schema.sql).

**Guess:** which runs out first when events arrive faster and faster: the server's CPU, the database's CPU, or
something else? And which of the four questions is slowest?

```bash
make lab STEP=0
```

**Look at** the panels "What active sessions wait on" and "CPU used, % of its cap" in Grafana, during the last
test. Then ask Postgres how it finds one user's events:

```sql
EXPLAIN ANALYZE SELECT * FROM events WHERE project_id = 1 AND distinct_id = 'x' ORDER BY timestamp DESC LIMIT 101;
```

<details>
<summary><b>What we found</b></summary>

- **The log limits writes.** A commit is only safe when the write-ahead log is on disk, so each one waits for a flush
  (`WalSync`), or for its turn (`WALWrite`). In the published run, Postgres used about half of its CPU when it failed.
- **Every query reads the whole table,** also when it needs only a few rows. The plan says `Seq Scan`.
- **Active users per week is slowest,** because counting different people means sorting them.
- **16 clients stop ingest almost completely.** Their scans take all of the CPU, and they hold the database connections
  that events need.

To test the first point, the write-up turned off waiting for the flush, and the rate doubled. That is a diagnosis and
not a fix, because a crash then loses events that were already confirmed. [Full write-up](step-0/README.md)

</details>

## Step 1: two indexes

An index is a sorted copy of some columns, so a query can go straight to its rows. Every insert has to update it too.

**Guess:** which question gets faster, and which gains nothing? What does an index cost?

```bash
make lab STEP=1
```

**Look at** the size of each index. An event itself takes about 300 bytes:

```sql
SELECT indexrelname, pg_relation_size(indexrelid) / (SELECT count(*) FROM events) AS bytes_per_event
FROM pg_stat_user_indexes WHERE relname = 'events';
```

<details>
<summary><b>What we found</b></summary>

- **Active users per week gains a lot,** because its index already holds people in order, and nothing needs sorting.
- **Top countries gains nothing.** The country is inside the JSON, so Postgres still has to read each event. It can even
  get slower, as in the table above.
- **Queries still stop ingest.** They are faster, but the clients never pause, so they just ask more of them.
- **The best index was left out.** An index by user made one user's events 700 times faster, but people arrive in
  random order, so its entries land all over it. That made Postgres write three to four times as much log, and at
  10M events ingest failed.

The surprise was that Postgres first chose the wrong index, and was slower than without any. It reused one plan
for all values, and that plan didn't know how many events a date range has. [Full write-up](step-1/README.md)

</details>

## Step 2: many events in one commit

Events of all requests go into a [queue in memory](https://github.com/aryeko/meltedfunnel/blob/step-2/internal/ingest/writer.go). Four
writers take whatever is waiting and store it with one commit. A client still gets `ok` only after that commit.

**Guess:** would it help if a writer waited 10 ms for a fuller batch?

```bash
make lab STEP=2
LABEL=wait BATCH_WAIT=10ms make lab STEP=2
make lab-compare
```

**Look at** the panel "Batches" while the rate goes up. Nobody sets the size of a batch, so why does it grow?

<details>
<summary><b>What we found</b></summary>

- **Batches grow by themselves.** While a commit waits for the disk, more events queue up, and the next batch is
  larger. A slow disk makes batching work better.
- **Waiting halved the rate,** also on the small machine above: 12,800 held instead of 25,600. Each connection waits for its answer before it sends again. With 256 connections and
  10 ms per answer, a client can't send more than 25,600 requests a second, however fast the server is. This is Little's law.
- **A retry is now safe,** because a unique index on the project and the event's `uuid` skips what is already there.
- **16 clients still stop ingest** at 10M events and 12,800 per second. Fewer commits don't free the CPU that queries use.
  With the lab's smaller load, it may only just fail.

[Full write-up](step-2/README.md)

</details>

## Step 3: totals and partitions

Two small tables count events and list weekly users [while events are stored](https://github.com/aryeko/meltedfunnel/blob/step-3/internal/postgres/rollups.go).
The events table is split by week, and at most four queries run at once.

**Guess:** most answers now take under a millisecond. Is that enough to save ingest from 16 clients, or is the limit of
four queries needed as well?

```bash
make lab STEP=3
LABEL=nolimit MAX_QUERIES=16 make lab STEP=3
make lab-compare
```

**Look at** how few rows hold the answers now:

```sql
SELECT (SELECT count(*) FROM events) AS events, (SELECT count(*) FROM daily_counts) AS totals;
```

<details>
<summary><b>What we found</b></summary>

- **Faster queries alone weren't enough.** At 10M events and 12,800 per second, ingest got from 576 to 5,646 events per second.
  A client that gets its answer sooner asks again sooner, until the CPU is gone.
- **The limit fixed it.** Twelve clients now wait in the server instead of competing in the database. With the lab's
  smaller load, ingest holds without the limit too, but its p99 was 143 ms instead of 58 on the small machine.
- **The index by user came back.** Split by week, each part is small enough to stay cheap.
- **Weekly users are listed and not counted,** because counts of different people can't be added up: someone active on
  two days would count twice.
- **The price:** without queries, ingest holds half of what it did in step 2.

[Full write-up](step-3/README.md)

</details>

## Step 4: a database for questions

Totals only answer what somebody counted in advance. "Top browsers" still reads every event. Now a
[worker](https://github.com/aryeko/meltedfunnel/blob/step-4/internal/copier/copier.go) copies events to ClickHouse about once
a second, and all queries go there.

**Guess:** which questions get slower than in step 3? And what happens to events while ClickHouse is down?

```bash
make lab STEP=4
```

**Look at** the size of each column. Postgres stores whole rows, and ClickHouse stores each column by itself:

```bash
docker exec -it meltedfunnel-lab-clickhouse-1 clickhouse-client --user meltedfunnel --password meltedfunnel -d meltedfunnel \
  -q "SELECT name, formatReadableSize(data_compressed_bytes) AS on_disk, formatReadableSize(data_uncompressed_bytes) AS raw
      FROM system.columns WHERE database = 'meltedfunnel' AND table = 'events' FORMAT PrettyCompact"
```

Then stop ClickHouse with `docker stop meltedfunnel-lab-clickhouse-1`, watch the panel "How far charts lag", and start it again.

<details>
<summary><b>What we found</b></summary>

- **The four usual questions got slower,** from under 1 ms to 20 to 360 ms at 100M events, because they count events again. That is
  the price for answering any question.
- **Top browsers at 100M events went from about 7 s to 0.38 s.** ClickHouse reads only the columns that it needs, for one project and event name.
- **More hardware didn't fix it.** Postgres with twice the CPU and memory still took 6.6 s. This control run was needed to be fair,
  because step 4 has a second database.
- **Queries no longer touch ingest,** and events are stored while ClickHouse is down. The worker catches up afterwards.

[Full write-up](step-4/README.md)

</details>

## Step 5: funnels, retention and people

A person often has several IDs: a random one before they log in, and a known one after. This step
counts people instead of IDs, also in events from before the login. The lab gives three in ten people a second ID.

**Guess:** what runs out first when several people ask for funnels at once: time or memory?

```bash
make lab STEP=5
```

**Look at** [how a funnel is counted](https://github.com/aryeko/meltedfunnel/blob/step-5/internal/clickhouse/people_query.go).

<details>
<summary><b>What we found</b></summary>

- **Time ran out first.** At 100M events a funnel takes 0.24 s alone, and 1.5 s when four people ask at once, because each one already
  uses every CPU.
- **The first version ran out of memory.** It kept every combination of a person's events that could still finish the funnel. For a
  busy person and ten steps, that is a huge number. The fix goes through the events once.
- **Links between IDs are looked up in each query,** and no old event is rewritten. That costs 3 to 7% per query.

[Full write-up](step-5/README.md)

</details>

## After the steps

`make lab-compare` now has a row for each step. Three questions to answer from it:

1. Which step would you run for an app with 1,000 events a minute and one person looking at charts?
2. Which step stores the most events per second, and why isn't it the last one?
3. Which change would you try next? Predict what breaks first, then [measure it](../bench/README.md).

The dashboard has a [story of its own](dashboard/README.md): six charts at the same moment did what no single query had done.

**Did your numbers disagree with the write-ups?** That is worth knowing, because all of them come from one machine. Please
[share them](https://github.com/aryeko/meltedfunnel/issues/new?template=results.yml).
