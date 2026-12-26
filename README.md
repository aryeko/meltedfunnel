# meltedfunnel

Self-hosted product analytics, built in measured steps: start naive, break it under
load, fix it, repeat.

**Status:** step 0, in progress. Events can be sent and stored. Queries, the
benchmark and the dashboard for end users do not exist yet.

## Run it

You need Docker.

```bash
docker compose up -d --build
```

Send an event:

```bash
curl http://localhost:8000/i/v1/analytics/events \
  -H 'Authorization: Bearer mf_dev_token' \
  -H 'Content-Type: application/json' \
  -d '{
    "created_at": "2026-12-26T12:00:00Z",
    "batch": [{
      "event": "signed_up",
      "uuid": "019b5a00-0000-7000-8000-000000000001",
      "distinct_id": "user_123",
      "timestamp": "2026-12-26T12:00:00Z",
      "properties": {"country": "IL"}
    }]
  }'
```

The API is a subset of [PostHog's capture v1](https://posthog.com/docs/api/capture-v1).
`ok` means the event was committed to Postgres.

## Watch it

```bash
docker compose --profile observability up -d --build
```

Open [the dashboard](http://localhost:3000/d/meltedfunnel-run). It shows load,
latency, Postgres activity and container resources on one time axis. This profile
mounts the Docker socket, so use it only on your own machine.

For benchmarks, give Docker about 20 GB of memory: Postgres alone
may use 8 GB.

## Develop it

You need Go 1.27 or later. `make test` runs the tests against the Postgres
container, each in its own temporary database. `make check` checks formatting and
runs vet.
