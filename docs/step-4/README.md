# Step 4: ClickHouse

Postgres still accepts every event. A worker inside the server copies them to ClickHouse about
once a second, and all queries read from there. Why, and what else was considered, is in the
[design](design.md).

**The benchmark has not run yet.** Results will be added here.

## Upgrading

Start the new server on the old database. Run only one server until the upgrade is finished. It
does the rest:

1. It adds a transaction number to the events table and builds one index on it. Events are not
   rewritten. A database from before step 3 is also split into weekly partitions first, which
   needs as much free disk as the events use.
2. The worker copies the old events, about 400,000 at a time, and new ones alongside. Queries
   stay on Postgres meanwhile.
3. When ClickHouse has the same events, for each project and week, queries move there. The
   totals and the query indexes in Postgres are dropped.
4. Weeks older than `KEEP_WEEKS` (5) are dropped from Postgres. Set it to `0` before the
   upgrade to keep them.

## When copying stops

Events are still accepted. `mf_copy_lag_seconds` keeps rising, and the server's log says why.
It tries again every five seconds.

| The log says | What happened |
|---|---|
| `no such host`, `connection refused` or a timeout | ClickHouse is down. Copying continues when it is back |
| `ClickHouse has … events, but … were copied to it` | The two databases do not belong together, for example because one was deleted or restored from an older backup |
| `was this database restored?` | Postgres was restored into a new database, where transaction numbers start over |

**After restoring both databases from backups of the same moment**, taken while the server was
stopped, tell Postgres which events are copied. Run this before the server starts:

```sql
BEGIN;
UPDATE events SET stored_xid = CASE WHEN stored_xid < copied_below THEN '0'::xid8
                                    ELSE pg_current_xact_id() END FROM copy_state;
UPDATE copy_state SET copied_below = pg_current_xact_id();
COMMIT;
```

It rewrites every event that Postgres still has. It must not be used if a batch was
unfinished, which is when `copying_below` in `copy_state` or `to_page` in `copy_old_weeks` is
set.
