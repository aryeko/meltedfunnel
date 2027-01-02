<h1><img src="web/public/icon.svg" alt="" width="28"> meltedfunnel</h1>

**Product analytics that you host yourself, and the full story of how it learned to scale.**

meltedfunnel shows who uses your app, where they drop off and whether they come back. It began as one
Postgres table. At every step it was put under load until it broke, and it only changed when a
measurement showed why. The code, benchmark and results of every step are here, and you can replay them.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/images/dashboard-dark.png">
  <img alt="A board: people by signup week as a city of blocks, with a funnel, signups per week and countries below" src="docs/images/dashboard-light.png">
</picture>

**[Website](https://aryeko.github.io/meltedfunnel/)** · **[Try it](#try-it)** · **[Replay the steps](docs/lab.md)** · **[Results](docs/results.md)** · **[Browser SDK](docs/sdk.md)** · **[API](docs/api.md)** · **[All docs](docs/README.md)**

## Try it

You need Docker, `git` and `make`. This starts it with 26 weeks of made-up data. If Docker has fewer than
4 CPUs, say how many, such as `CPUS=2 make demo`:

```bash
git clone https://github.com/aryeko/meltedfunnel.git
cd meltedfunnel
make demo
```

Open http://localhost:8000, log in with `melted-funnel` and pick the project **Demo**. `make down`
stops it. For real use, choose your own password as in [Running meltedfunnel](docs/operations.md).

Then send an event of your own. It shows up in the project **Development** about a second later:

```bash
now=$(date -u +%FT%TZ)
curl http://localhost:8000/i/v1/analytics/events \
  -H 'Authorization: Bearer mf_dev_token' -H 'Content-Type: application/json' \
  -d '{"created_at": "'$now'", "batch": [{"event": "signed_up", "distinct_id": "user_123",
       "uuid": "019b5a00-0000-7000-8000-000000000001", "timestamp": "'$now'",
       "properties": {"country": "IL"}}]}'
```

To record a website, paste one tag into it: the [browser SDK](docs/sdk.md) sends page views by itself, and
events and logins when you tell it to.

The API follows a subset of [PostHog's](https://posthog.com/docs/api), so its names may look familiar.

## What broke, and what fixed it

Two tests run through the project, both on top of 10 million stored events. One only writes, and looks for
the highest rate that holds. The other sends 12,800 events each second while 16 clients ask questions
without a pause. That load is the same for every step so that they can be compared; it isn't the limit.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/images/journey-dark.svg">
  <img alt="Events stored per second. Writes only: 12,800 or more in step 0, 12,800 in step 1, 51,200 in step 2, 25,600 in 2 of 3 runs in steps 3 and 4, not measured in step 5. With 16 clients querying, of 12,800 sent: about 250 in step 0, 580 in steps 1 and 2, 12,790 in step 3, and 12,800 in steps 4 and 5" src="docs/images/journey-light.svg">
</picture>

Step 2 writes the fastest, at 51,200 events per second, but almost stops once people ask questions. Steps 3
and 4 gave up half of that rate to keep storing events while they answer.

| Step | What broke | What changed | What was learned |
|---|---|---|---|
| [0](docs/step-0/README.md) | | One Postgres table, one insert per event | The disk limits writes, not the CPU: every commit waits for the log |
| [1](docs/step-1/README.md) | Every query read the whole table | Two indexes | A third one made its query 700 times faster and broke ingest |
| [2](docs/step-2/README.md) | Every event paid for its own commit | Many events in one commit | Waiting to fill a batch halved the rate |
| [3](docs/step-3/README.md) | 16 clients querying stopped ingest | Totals, weekly partitions, 4 queries at once | Faster queries weren't enough, because clients just ask more |
| [4](docs/step-4/README.md) | Questions that nobody counted in advance took 7 s | ClickHouse answers the queries | Twice the hardware for Postgres still took 6.6 s |
| [5](docs/step-5/README.md) | Funnels and retention were missing | Funnels, retention, several IDs per person | The first funnel ran out of memory |
| [App](docs/dashboard/README.md) | Six charts at once took 2.7 s | A cache, and properties split by name | ClickHouse had joined two tables the wrong way around |

All numbers were measured on one Apple M5 Max with Docker limits, so yours will differ. The
[results page](docs/results.md) has them side by side, and says where steps can't be compared directly.

## See why it broke

Prometheus and Grafana have been part of the project since step 0. One dashboard puts the load, latency,
Postgres, ClickHouse and the machine on the same time axis, with every benchmark run marked:

<img alt="The top of the Grafana dashboard: peak rate, ingest and query p99, the benchmark runs on a timeline, and charts of load and latency below" src="docs/images/benchmark-dashboard.png">

This is the top part, during a small trial at 800 events per second, not one of the results above. It's
optional: `make observe` starts it at http://localhost:3000/d/meltedfunnel-run. Use it only on your own
machine, because it [mounts the Docker socket](docs/operations.md).

## Break it yourself

```bash
make lab STEP=0
```

This fetches the code of that step, loads a million events, and runs the same three tests as for every
other step. It took about four minutes per step on a small machine with 4 CPUs. The
**[lab guide](docs/lab.md)** asks for your guess first, then says what to look at and why it happens.

## How it works

```mermaid
flowchart LR
    apps["Your apps"] -->|events| server["<b>Go server</b><br/>API and dashboard"]
    people["Dashboard<br/>and scripts"] <-->|questions| server
    server -->|"batches, then ok"| pg[("<b>Postgres</b><br/>the last five weeks,<br/>keys and boards")]
    pg -->|"copied about once a second"| ch[("<b>ClickHouse</b><br/>all events")]
    ch -->|answers| server
```

- **`ok` means stored.** The server answers after the event is committed to Postgres, and a retry is stored once.
- **Queries can't slow down ingest,** because they run in another database.
- **Answers are checked.** Each benchmark compares the server's answers with ones worked out without SQL.

## Status

Steps 0 to 5, the dashboard and the browser SDK are done. So are deleting one person's data and
[a limit on how long events are kept](docs/operations.md#delete-old-events).
[Backups](docs/operations.md#backups) are made every night if you turn them on, and one command
[restores](docs/operations.md#restore) them. Still missing for version 1.0: packaged releases.
Copies of ClickHouse on more than one server are [in progress](https://github.com/aryeko/meltedfunnel/pull/26).

Until 1.0, treat it as something to learn from and try out, not as the only home of data you need.

## Contribute

Repeating a step on other hardware is as welcome as code. [CONTRIBUTING.md](CONTRIBUTING.md) says how to
do both. Please report security problems [privately](SECURITY.md).

[MIT](LICENSE) © Arye Kogan
