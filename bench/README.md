# Benchmarks

One command reloads the data, runs a benchmark three times and saves what it measured:

```bash
make bench RUN=ingest
```

This deletes every event in the local database. If the table has events, the first run
stops until you add `REPLACE=1`.

| `RUN` | Question | How |
|---|---|---|
| `ingest` | What event rate holds? | One event per request, doubling the rate every 60 s until it fails |
| `batch` | Do bigger requests help? | The same with 10 and 100 events per request |
| `queries` | How slow is each query at this data size? | Each query alone: once with empty caches, then 100 times |
| `mixed` | Do reads and writes hurt each other? | A fixed event rate with 0, 1, 4 and 16 clients querying. Needs `RATE`: half of what `ingest` held |

Options: `EVENTS` (default 1,000,000), `SEED` (1), `REPEATS` (3), `STAGE` (60s),
`MAX_RATE` for ingest, and `MONITORING=0` to run without Prometheus and Grafana.

## When something fails

- **Ingest** fails at the first stage where p99 is over 250 ms, more than 0.1% of events
  are not `ok`, or less than 99% of the events sent are committed before the stage ends.
- **A query** fails when its warm p99 is over 1 s. The server stops any query at 60 s.
- **A run is invalid** if the generator falls behind its own schedule. That says nothing
  about the server.

## How it measures

- Events are sent on schedule even when the server is slow, and latency counts from the
  scheduled time. Waiting for each answer first would hide the queue.
- At most 256 requests are open at once. When a stage ends, requests still waiting are
  not sent, and count as failed with the time they had waited.
- A p99 needs at least 100 samples.
- Every query answer is compared with the expected one.
- After an ingest run, the rows in Postgres are counted. A run fails if there are fewer
  than the server acknowledged.
- `queries` empties the operating system's cache for all of Docker, using a privileged
  container.

## Results

Each run gets a folder in `bench/out/results/`, which git ignores:

| File | Holds |
|---|---|
| `report.json` | Results, with hardware, commit, dataset and Postgres settings |
| `requests-<stage>.csv.gz` | Every request: scheduled time, latency and result |
| `series.csv` | The main dashboard series, one row per second |
| `plan-<query>.txt` | How Postgres ran each query, from warm query runs |

Published numbers come from `report.json`. The dashboard link printed after a run
explains them: it shows load, latency, Postgres and the machine on one time axis, with
each stage marked.
