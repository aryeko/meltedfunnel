# Step 0: one table, one insert per event

The naive version. Every event is its own transaction in one Postgres table with no
indexes, not even a primary key. This is the baseline for every later step.

**Result:** it holds **25,600 events per second**, and at **10M events** the slowest
query passes one second.

- **Writes** are limited by flushing the write-ahead log to disk, which every commit
  waits for. CPU is only about half used.
- **Reads** are limited by scanning the whole table. Time grows with the table.
- **Together** they fail much earlier: four clients running queries cut ingest from
  12,800 events per second to about 5,400.

## Setup

| | |
|---|---|
| Machine | Apple M5 Max, 36 GB, macOS 27.3 |
| Docker | Docker Desktop 29.10.2 with 18 CPUs and 20 GB |
| Postgres | 19.0, default settings except more statistics; capped at 4 CPUs and 8 GB |
| Server | Go, 16 database connections; capped at 4 CPUs and 2 GB |
| Load client | In Docker on the same machine; capped at 4 CPUs |
| Data | Generated, seed 1. 303 bytes per event |

A rate **holds** when, for 60 seconds, p99 stays within 250 ms, at least 99.9% of events
are stored, and throughput reaches 99% of the target. A query **fails** when its warm p99
is over 1 second. [bench/README.md](../../bench/README.md) explains how it measures.

Docker Desktop's virtual disk decides how long a log flush takes. On a Linux server the
write numbers may be very different.

## Writes

Each run starts from 1M events and doubles the rate every 60 seconds. Every setup held
25,600 and failed at 51,200, in three of three repeats.

| Events per request | Held | Reached at 51,200/s | p99 at 25,600/s |
|---|---|---|---|
| 1 | 25,600/s | 31,300 to 32,000/s | 15 to 72 ms |
| 10 | 25,600/s | 34,700 to 36,300/s | 9 to 44 ms |
| 100 | 25,600/s | 37,300 to 38,100/s | 35 to 69 ms |

```bash
make bench RUN=ingest
make bench RUN=batch REPLACE=1
```

Bigger requests save HTTP work: the server's CPU at 25,600 events per second drops from
1.7 cores to 0.8. They don't save commits, because the server still stores events one by
one.

### What runs out

At the failing stage, with one event per request:

- Requests queued for a database connection. On average 15 of 16 were in use.
- One connection was always flushing the log (`WalSync`), and 8 to 9 more were waiting
  their turn (`WALWrite`).
- Postgres used 2.1 of its 4 CPUs and the server 2.2. Neither was throttled.

To test this, one run turned off waiting for the flush (`synchronous_commit = off`).
**It held 51,200 events per second, twice as much.** At 102,400 the load client could not
keep up, so the limit above that is unknown. This is a diagnosis, not a fix: a crash can
then lose events that were already acknowledged.

## Reads

Each query alone, one client, median of a warm run. Ranges cover three repeats.

| Query | 1M events | 10M events | 100M events |
|---|---|---|---|
| Events per day | 0.03 s | 0.30 s | 7.5 to 8.2 s |
| Active users per week | 0.13 s | **1.25 to 1.30 s** | 18.0 to 18.1 s |
| Top countries | 0.03 s | 0.30 s | 7.9 to 9.2 s |
| One user's latest events | 0.02 s | 0.25 s | 8.5 to 8.7 s |

```bash
make bench RUN=queries EVENTS=10000000 REPLACE=1
```

Weekly users fails at 10M, and all four fail at 100M.

- **All four scan the whole table**, even to return 101 events of one user. See the
  [plans at 10M events](plans-10m/).
- **Weekly users is slowest** because it counts distinct users: Postgres sorts 2.8M rows,
  and the sort spills to disk. The answer itself is only 13 rows.
- **100M is 14 to 35 times slower than 10M**, for 10 times the data. The table is then
  30 GB and does not fit in Postgres's 8 GB, so it is read from disk every time, at about
  2.7 GB per second.

First runs with empty caches took 0.03 to 0.26 s at 1M, 0.24 to 1.40 s at 10M and 8.4 to
19.6 s at 100M. Only Docker's caches are emptied; macOS may still have kept some data.

## Reads and writes together

12,800 events per second, half of what held, on 10M events. Clients run the four queries
in turn without pausing.

| Query clients | Events stored | Ingest p99 | Postgres CPU | Weekly users, median |
|---|---|---|---|---|
| 0 | 12,800/s | 1 ms | 0.6 of 4 | |
| 1 | 12,800/s | 38 ms | 3.8 of 4 | 1.7 s |
| 4 | **5,300 to 5,500/s** | 34 to 35 s | 4.0 of 4 | 5.5 to 5.6 s |
| 16 | **240 to 260/s** | 58 s | 4.0 of 4 | 12.5 to 14.3 s |

```bash
make bench RUN=mixed EVENTS=10000000 RATE=12800 REPLACE=1
```

Two things run out at once. Scans take all of Postgres's CPU, and with 16 clients the
queries also hold nearly all 16 database connections, so events wait for one.

## Predictions

Made by Arye before the runs, shortened here.

| Prediction | Measured |
|---|---|
| The server's request rate and handler code limit ingest | No: the log flush does. Inserting without an index is cheap, as predicted |
| 100 events per request store about as many events (revised during the run, after learning that the server doesn't batch writes) | Yes |
| All queries scan the full table and slow down as it grows | Yes |
| Top countries is slowest, because its query is nested | No: weekly users is. The nested part is almost free |
| Weekly users is heaviest as data grows, because of streaming results | Yes, but because of the sort |
| Queries slow ingest down when they load the database's CPU | Yes, and they also hold its connections |

## Checks

- **Where the load comes from.** From outside Docker on the same machine (one run) and
  from a second Mac over Wi-Fi (three runs), only 6,400 to 12,800 events per second held.
  Both enter Docker through its port forwarding, the likely cause. So the client stays in
  Docker.
- **More open requests.** 1,024 instead of 256 changed nothing (one run).
- **Cost of monitoring.** Without it, the same 25,600 held, and the peak was 32,500
  instead of 31,300 to 32,000 (one run).
- **Correctness.** After every load, 260 query answers matched the expected ones. No
  acknowledged event was missing after any ingest run.

## Known problems

- **One failed read.** At 100M events, one of about 150 warm queries failed: Postgres
  found four pages with a wrong checksum. Reading the whole table again afterwards found
  no damage, so the data on disk was fine. The cause is unknown.
- **Retried events are stored twice**, because nothing makes an event unique yet.

## Raw results

[reports/](reports/) has the `report.json` of every run, named by start time in UTC. Some
harness fixes were made between runs. The server, the SQL and the container limits stayed
the same.

| Runs | Commit in the report | Same code on `main` |
|---|---|---|
| First three ingest runs | `449938f` | `449938f` |
| Load from outside Docker | `817bf80` | `817bf80` |
| 1,024 open requests, batch | `05565a2` | `0ffd422` |
| Queries | `8bee26b` | `4b25097` |
| Mixed, no monitoring, no flush | `2448a1c` | `2448a1c` |

## Next

Step 1 adds indexes. They should help most where a query needs few rows, such as one
user's events, and they make every insert do more work.
