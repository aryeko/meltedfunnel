# Dashboard: technical design

The dashboard ships inside the server's binary and asks the same HTTP API as any script, so
nothing on screen is out of reach for `curl`. It adds no database.

```
Browser (React)                      Scripts                 Apps
  |  page, session cookie              |  read key             |  write key
  v                                    v                       v
+------------------------------ Go server ------------------------------+
|  Pages, login, projects,       Query API                Capture API   |
|  keys, boards, charts                                                 |
+----------|--------------------------|-------------------------|-------+
           v                          v                         v
        Postgres                  ClickHouse                Postgres
```

## Server

**Login.** There is one admin password. It comes from `ADMIN_PASSWORD`, or is made up at the
first start and written to the log once. Postgres holds a PBKDF2 hash. A session is a random value
in an `HttpOnly`, `SameSite=Strict` cookie that lasts 30 days. Postgres holds its hash, so a
restart ends no session, and a new password ends all of them. After 10 wrong passwords in a minute,
login waits for the next one. This limit is for everyone together, because behind a proxy all
requests can come from one address. Someone who guesses can therefore keep the admin from logging
in, but not end a session. Go's `CrossOriginProtection` refuses changes that a page of another site
asks for.

**Keys.** They moved from two columns of `projects` into `project_keys`, so a project can have
several and lose one. The columns stay, and each start copies the keys that are missing. A revoked
key keeps its row, so it never comes back. Both APIs check keys in memory, as before, and a change
counts at once. This assumes one server, like the rest of v1.0.

**Boards and charts.** The API calls them `dashboards` and `insights`, as PostHog does. A chart
belongs to one board and is stored as its query without dates. It is checked by the parser that
runs it, so a chart that cannot run cannot be saved. The dates belong to the board, for example
`-12w`. Only the browser turns them into days, so one place says what "last 12 weeks" means.

**Answers are kept for a minute,** in the server's memory, at most 1,000 of them. If several people
open a board together, each question runs once and all of them get its answer. It goes on when the
person who asked first leaves, and stops when nobody waits any more. Errors are not kept, and
neither are lists of events, because those show whether something just arrived. Each chart says from
when its answer is, and can be refreshed. This assumes one server too. It exists because a board
missed its limit at 100M events; see the [measurements](README.md).

**Properties are split into names and values** in ClickHouse, so that a filter does not have to
parse the JSON text of every event. The table `events_v2` holds them as a map from a name to the
JSON text of its value. ClickHouse spreads this map over several files by name, so a query for one
property reads only a part of it. The values stay JSON text, because only that tells `"7"` from `7`
and `"null"` from `null`, and because the API can then give back exactly what was sent. The
alternative was ClickHouse's `JSON` type: faster still, but it treats names with dots, `null` and
mixed types differently, which would change some answers.

An older table is converted when the server starts, in Go rather than in SQL, because ClickHouse's
own functions rewrite numbers such as `5.0`. It goes month by month, and drops an old month only
once the new table has all of it. A batch that was cut off before the upgrade is left out and then
copied again, because the new table cannot know which part of it was stored.

**First run.** It needs no query of its own: an empty list of `event_definitions` means that no
event has arrived.

## Browser app

React, TypeScript and Vite in `web/`. React is the only library that runs in the browser.

- **The address holds the view:** project, board, dates, filters and the chart in Explore. A
  reload, the back button and a copied link give the same view.
- **Dates:** "last 12 weeks" is 12 finished weeks, Monday to Sunday. "Last 28 days" includes
  today, so a new project shows its first events at once. All dates are in UTC.
- **Each chart loads alone** and shows its own error. Leaving a page cancels its queries.
- **A week in progress is called that.** "Last 28 days" can end in the middle of a week. Retention then
  shows that week too and says "so far", and the shares it opens with are from the last finished week.
- **Comparing with the period before** asks for both in one query and splits the answer.
- **Keyboard:** the block city is one stop for Tab, and arrow keys move between blocks. The
  table has the same numbers for screen readers.
- **Fonts come from the binary,** so an installation makes no request to anyone else. The content
  policy allows only the server itself.
- **The Go code builds without Node.** The server then answers the API and says how to build the
  pages. The Docker image builds both.

Not in this version: moving charts on a board, and renaming or deleting projects.
