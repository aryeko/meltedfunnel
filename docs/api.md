# API

Everything in the dashboard comes from this API, so a script can ask for it too. The address and
keys below are those of a new install on your own machine.

## Send an event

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
`ok` means the event was committed to Postgres. Events from all requests are committed
together in batches. A worker copies them to ClickHouse about once a second, and queries read
from there, so a new event shows up in them a moment later.

Retrying is safe: a project stores each `uuid` and `timestamp` once, and later copies are
answered `ok` and skipped. Send the same timestamp again when you retry. A database that
already holds duplicates, from a version before this rule, stops the server from starting
until they are deleted.

`drop` means that an event can never be stored, and `details` says why. With a [limit on how long events
are kept](operations.md#delete-old-events), that includes `event_too_old`.

On a website, use the [browser SDK](sdk.md). Pages of every site may send events. For them there is a second path,
`/i/v1/e`, which does the same: common lists of ad blockers block the long one. Queries can't be
sent from other sites.

## Ask a question

Count events per day:

```bash
curl http://localhost:8000/api/projects/1/query/ \
  -H 'Authorization: Bearer mf_dev_read_key' \
  -d '{"query": {
    "kind": "TrendsQuery",
    "dateRange": {"date_from": "2026-12-20", "date_to": "2026-12-26"},
    "series": [{"kind": "EventsNode", "event": "signed_up", "math": "total"}]
  }}'
```

These queries are supported, with field names from PostHog's query API. Any other
field returns `400`, because ignoring a filter would return a wrong number that looks
right.

| Question | How to ask |
|---|---|
| Events per day | `TrendsQuery` as above |
| Active users per week | `"interval": "week"`, `"event": null`, `"math": "dau"` |
| Top values of a property | Add `"trendsFilter": {"display": "ActionsBarValue"}` and `"breakdownFilter": {"breakdown": "country", "breakdown_limit": 10, "breakdown_hide_other_aggregation": true}` |
| One user's latest events | `EventsQuery`, shown below. Without `properties`, everyone's. `"event"` keeps one name, and `"orderBy": ["timestamp ASC"]` starts with the oldest. `"offset": 100` continues after the first 100 |
| Funnel | `FunnelsQuery`, shown below |
| Weekly retention | `RetentionQuery`, shown below |

```bash
curl http://localhost:8000/api/projects/1/query/ \
  -H 'Authorization: Bearer mf_dev_read_key' \
  -d '{"query": {
    "kind": "EventsQuery",
    "select": ["timestamp", "event", "properties"],
    "properties": [{"key": "distinct_id", "type": "event_metadata", "operator": "exact", "value": "user_123"}],
    "after": "2026-12-01T00:00:00Z",
    "before": "2027-01-01T00:00:00Z"
  }}'
```

### Funnel

How many people view a page, then sign up, then order, within 7 days of the view:

```bash
curl http://localhost:8000/api/projects/1/query/ \
  -H 'Authorization: Bearer mf_dev_read_key' \
  -d '{"query": {
    "kind": "FunnelsQuery",
    "dateRange": {"date_from": "2026-12-01", "date_to": "2026-12-31"},
    "series": [
      {"kind": "EventsNode", "event": "page_viewed"},
      {"kind": "EventsNode", "event": "signed_up"},
      {"kind": "EventsNode", "event": "order_completed"}
    ],
    "funnelsFilter": {"funnelWindowInterval": 7, "funnelWindowIntervalUnit": "day"}
  }}'
```

### Retention

How many of the people who first signed up in each week came back in later weeks:

```bash
curl http://localhost:8000/api/projects/1/query/ \
  -H 'Authorization: Bearer mf_dev_read_key' \
  -d '{"query": {
    "kind": "RetentionQuery",
    "dateRange": {"date_from": "2026-11-30", "date_to": "2026-12-27"},
    "retentionFilter": {
      "period": "Week",
      "totalIntervals": 8,
      "retentionType": "retention_first_ever_occurrence",
      "targetEntity": {"id": "signed_up", "type": "events"},
      "returningEntity": {"id": null, "type": "events"}
    }
  }}'
```

### Filters

Trends, breakdowns, funnels and retention accept filters on event properties. Add them next
to `kind`:

```json
"properties": [
  {"key": "country", "type": "event", "operator": "exact", "value": "DE"},
  {"key": "browser", "type": "event", "operator": "is_not", "value": "Safari"}
]
```

All filters must match. They pick events, not people: in a funnel, the event of every step has
to match. `is_not` also keeps events that don't have the property. Values are compared as
text, so write a number as `"7"`.

Days and weeks are in UTC, and weeks start on Monday.

### Cached answers

The answer to a trend, breakdown, funnel or retention is kept in memory for a minute. If
someone asks the same again, the answer has `"is_cached": true` and `last_refresh`, the time it
was worked out. Add `"refresh": "force_blocking"` next to `query` for a new one. `QUERY_CACHE`
sets how long answers are kept, and `0s` turns this off.

## Names of events and properties

To see which events and properties a project has, the most common first:

```bash
curl http://localhost:8000/api/projects/1/event_definitions/ \
  -H 'Authorization: Bearer mf_dev_read_key'
curl -G http://localhost:8000/api/projects/1/property_definitions/ \
  -H 'Authorization: Bearer mf_dev_read_key' \
  --data-urlencode 'event_names=["signed_up"]'
```

Without `event_names`, the second one returns the properties of all events. Both return at most
1,000 names.

## One person, several IDs

Before someone logs in, an app sends their events with a random ID. When they log in, send
`$identify` with the known ID and the random one:

```json
{"event": "$identify", "distinct_id": "user_123", "properties": {"$anon_distinct_id": "anon-7"}}
```

From about a second later, active users, funnels and retention count both IDs as one person,
also for past events. An `EventsQuery` with `"personId": "user_123"` in place of
`properties` returns the events of all their IDs.

To see all IDs of a person, when they were first and last seen, and how many events they have,
ask with any of them:

```bash
curl 'http://localhost:8000/api/projects/1/persons/?distinct_id=anon-7' \
  -H 'Authorization: Bearer mf_dev_read_key'
```

An ID that already belongs to a known user is not merged into another one, so two people
who share a computer stay two people.

## Delete a person

```bash
curl http://localhost:8000/api/projects/1/persons/bulk_delete/ \
  -H 'Authorization: Bearer mf_delete_...' \
  -d '{"distinct_ids": ["user_123"], "delete_events": true}'
```

This deletes everyone who has one of these IDs, at most 1,000 in one request, with all their other
IDs and all events. It cannot be undone. The key is of the kind `delete`, which can do nothing else,
so your server can offer "delete my account". An admin's session works too.

The answer is `202`, because the work starts about a second later. `GET` on
`/api/projects/1/persons/deletion_status/` lists the latest 100 requests:

| `status` | What it means |
|---|---|
| `pending` | The request waits. During an upgrade, or while files are rewritten at night, that can take a while |
| `hidden` | No query finds these people any more. `distinct_ids` and `events` say how many went |
| `wiped` | The events have left ClickHouse's files and Postgres, which has freed their space. This happens after 02:00 UTC. [What stays for longer](operations.md#delete-a-person) |

- `delete_events` must be `true`, because nothing else is stored about a person.
- An event from before the deletion that arrives later is deleted too. New events with the same ID
  start a new person, so stop sending them if that is not what the person wants.
- Other people's events stay, even if a property mentions the ID. So do backups and copies that you
  made before.

## Projects, keys and boards

These need the admin's session instead of a key:

```bash
curl -c cookies http://localhost:8000/api/login -d '{"password": "..."}'
curl -b cookies http://localhost:8000/api/projects/ -d '{"name": "My app"}'
```

| Path under `/api/projects/` | What it has |
|---|---|
| | All projects. A new one comes with a write key. `events_from` is the first day that is kept, if older events were deleted |
| `1/keys/` | Keys that send events (`"kind": "write"`) ask questions (`"read"`) or delete people (`"delete"`). `DELETE` ends one at once |
| `1/dashboards/` | Boards: `filters` holds the dates and property filters of all their charts |
| `1/insights/` | Charts: a `query` as above without its `dateRange`, because the dates are the board's |

A key is shown once, in the answer that creates it. A session also opens all queries above. It
lasts 30 days, and after 10 wrong passwords in a minute, nobody can log in until the next one.
