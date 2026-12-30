# Contributing

There are two good ways to help: run a step on other hardware, or change the code.

## Share results from your machine

Everything published so far comes from one Mac. Replay some steps with [the lab](docs/lab.md), then open
an issue with the form "Results from your machine". Results that disagree with the write-ups are the most useful.

## Change the code

For anything larger than a fix, open an issue first, so that nobody builds something that doesn't fit the
[product requirements](docs/prd.md).

Two rules are stricter here than in most projects:

- **A performance claim needs a measurement.** Run the same [benchmark](bench/README.md) before and after, on the
  same machine and data, and give the command, hardware and dataset size. Never estimate a result.
- **A new database, queue or cache needs a benchmark that shows the need for it.** Tools for measuring don't.

### Set it up

You need Docker, Go 1.27 or later, and Node 22 or later.

```bash
npm --prefix web ci && npm --prefix sdk ci
make check # formatting, types, common mistakes, and the dashboard's unit tests
make test  # Go tests against real databases, each test in its own temporary one
```

`make test` starts Postgres and ClickHouse in Docker. To test the dashboard in Chrome, start the demo first:

```bash
make demo
make e2e
```

This creates a few projects there. Without Chrome, run `npx playwright install chromium` in `web/` first.

`make sdk` tests the browser SDK in Chromium, Firefox and WebKit, without the server. Install them once with
`npx playwright install` in `sdk/`. With only your own Chrome, run
`CHROME=/path/to/chrome npm test -- --project=chromium` there.

To see changes to the dashboard at once, start the server and then Vite, which passes API calls on to it:

```bash
cd web && npm run dev
```

To run the server without Docker, build the pages with `make web` before it.

### Find your way

| Folder | What is in it |
|---|---|
| `cmd/server` | Starts the server and reads its settings |
| `internal/capture` | Accepts events over HTTP |
| `internal/ingest` | Groups events from all requests into batches |
| `internal/postgres` | Stores events, projects, keys and boards |
| `internal/copier` | Copies events from Postgres to ClickHouse |
| `internal/clickhouse` | The events table there, and all queries |
| `internal/query` | The query API and its cache |
| `internal/access`, `internal/workspace` | Login and keys, and the API for projects and boards |
| `internal/demo` | The made-up data of the demo project |
| `internal/bench`, `cmd/bench`, `bench` | Generates data, measures, and checks every answer |
| `web` | The dashboard, in React and TypeScript |
| `sdk` | The browser SDK, in TypeScript |
| `observability` | Prometheus and Grafana |

### Load test data

```bash
make load EVENTS=1000000
```

This fills the events table with generated data: 20 projects over 90 days, where a few projects, users and
event names have most of the events. The same `SEED` and `EVENTS` always give the same events.

It then waits until ClickHouse has them all, checks that both databases hold the same events, and runs 1,020
queries over HTTP. Each answer is compared with one worked out while generating, without SQL. `make verify`
repeats these checks, but a later `make up` lets Postgres drop these old events, unless you set `KEEP_WEEKS=0`.

If the table already has events, `make load` stops. Add `REPLACE=1` to delete them all first.

### Open a pull request

Keep it to one change, say why it's needed, and add a test for a fix. GitHub runs `make check`, `make cover`,
`make sdk` and `make e2e` again. `make cover` is `make test` and `make test-copies`, and it fails if they run less
than 80% of the server's code. Contributions are under the [MIT license](LICENSE).
