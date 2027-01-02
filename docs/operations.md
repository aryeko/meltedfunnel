# Running meltedfunnel

## Install and start

```bash
docker compose up -d --build
```

The first start makes up a password for the admin and shows it once in `docker compose logs server`.
Set `ADMIN_PASSWORD` to choose it yourself, or to replace one that you lost, which also ends all
sessions. It needs at least 8 characters.

The server and both databases may use 4 CPUs each. If Docker has fewer, set `CPUS`, such as
`CPUS=2 docker compose up -d --build`.

`make down` stops everything and keeps the data.

**Before other people can reach it:** all ports are bound to `127.0.0.1`, and the database passwords and
the first project's keys in [compose.yaml](../compose.yaml) are public. Change them, and put a
proxy with HTTPS in front of port 8000. Then turn on [backups](#backups).

## Demo data

`DEMO_DATA=1` adds a project with the last 26 weeks of a small made-up app, once.
`docker compose logs server` shows its ID, which is 2 on a new install, and its read key is
`mf_demo_read_key`. Nothing else can be sent to it.

## Backups

`BACKUPS=7 docker compose up -d` makes a backup every night and keeps the last seven. It is off by
default, because each one needs as much disk as ClickHouse uses. The first is made at once. To make one
yourself, such as before an upgrade:

```bash
docker compose exec server /server backup
```

That one stays until you delete its folder. New events are accepted meanwhile.

Backups go to the folder `backups` next to `compose.yaml`, or to `BACKUP_DIR`:

```text
backups/
  deleted-people           hashes of the IDs of deleted people
  2027-01-02T02-41-07/     when it was made, in UTC
    clickhouse.zip         all events
    postgres/              projects, keys, boards, logins and deletions
    about.json             the number of events for each project and month
```

- **Copy the folder to another machine**, with a tool such as restic or rclone. Otherwise you lose the
  backups with the disk. Always copy `deleted-people` too: a restore needs it to delete people
  again who were deleted after the backup.
- **Protect it like the server.** On Linux, only root and the user with ID 101 can read it. Backups are not encrypted and hold personal data. Keys and the
  admin's password are only in there as hashes.
- **Watch it.** If a backup fails, the log says why, and the server tries again after ten minutes. The
  metric `mf_last_backup_timestamp_seconds` says when the newest one was made.
- A backup whose name ends in `.unfinished` was interrupted. The next one removes it.
- Nightly backups are made after 02:00 UTC, once deleted people have left ClickHouse's files. So a
  deleted person is in none of them any more after as many nights as you keep.

### Restore

If you lost a volume or its data, stop the server, fill what is empty from a backup, and start again:

```bash
docker compose stop server
docker compose run --rm server restore                       # lists the backups
docker compose run --rm server restore 2027-01-02T02-41-07
docker compose up -d
```

Only empty databases are filled, so a restore never deletes events:

| Lost | Missing afterwards |
|---|---|
| ClickHouse | Nothing, if the backup is from a week that Postgres still keeps (`KEEP_WEEKS`). The server copies all later events from Postgres again |
| Postgres | Events that were not copied yet, usually those of the last second. Also keys, boards and projects that changed after the backup. A project from after the backup keeps its events, and needs a name and new keys |
| Both | Everything after the backup |

- The command says what it restored, and warns if events are lost.
- **To go back to a backup** although both databases are fine, delete their volumes first with
  `docker compose down --volumes`. This deletes all later events.
- People who were deleted after the backup are deleted again, for which the file `deleted-people` must be
  beside the backups. Nobody can be brought back from a backup that way. Take the newest copy of the file.
- `KEEP_MONTHS` applies when the server starts. Events that are too old by then are deleted again.
- All dashboard sessions end when Postgres is restored, and the password is that of the backup, unless
  `ADMIN_PASSWORD` is set.
- If it stops halfway, run it again. It needs as much free disk as the backup has.
- A backup can be restored by the same version of the server or a newer one.

Try it once before you need it. On another machine, copy the folder `backups` next to `compose.yaml`, and
run the same commands.

## Storage and limits

Postgres keeps the events of five weeks, then ClickHouse has the only copy. Set `KEEP_WEEKS`
to change that, or to `0` to keep everything in both.

### Delete old events

By default, every event is kept. `KEEP_MONTHS=12` keeps the current month and the 12 before it. When a
new month begins (in UTC), the oldest one is deleted for good, in all projects. The first start with a
limit deletes everything that is older, so check the number, and make a [backup](#backups) if you may need those events.

- The shortest limit is 2 months, and `KEEP_WEEKS` must be shorter than the limit.
- An event that is already too old when it arrives is not stored. Its result is `drop` with
  `event_too_old`.
- An event that a wrong clock put in the future is as old as its arrival.
- Weekly users and retention lose these months too. Someone's first signup is then the first one
  that is kept.
- Charts say from which day on events are kept, if their dates reach back further.
- IDs that a login joined are forgotten once that person has no events left.

### Delete a person

Open the person in the dashboard, or use [the API](api.md#delete-a-person). Settings lists all
deletions. They take turns with copying new events, so charts can be a little further behind while
one runs. For later events of the same person, Postgres keeps a hash of each ID and the time of the
deletion. If several servers run, one that did not do the deletion can show earlier answers for as
long as `QUERY_CACHE` says.

Deleting, also of old events, first only hides some rows. After 02:00 UTC, or when it next runs, the
server deletes these people's events from Postgres, frees their space there, and writes ClickHouse's
files again without them. It does this slowly, to leave room for queries, and a new deletion can
wait for minutes meanwhile. Three things can stay on the disk for longer, where no query reaches
them:

- Freed space in Postgres, until new rows overwrite it. The files of a week are deleted once it is
  older than `KEEP_WEEKS`.
- Postgres's write-ahead log, until that is overwritten.
- ClickHouse's log of queries, which can contain IDs, for about a week.

### Memory for queries

One query may use 1,500 MB of ClickHouse's memory. Over that it returns `422`. Set
`QUERY_MEMORY_MB` to change it.

## Upgrading

**From a version before properties were split:** the new server converts the events in
ClickHouse when it starts, one month at a time. It can be stopped and started again. 100 million
events took 4 minutes on an Apple M5 Max. Have one and a half times as much free disk as ClickHouse
uses, because files that it merges meanwhile are only deleted later. Until it is done, queries
return `503`. New events are accepted and show up afterwards. There is no way back to the older
version, so make a backup of both databases first.

**From a version without the table `activity`:** the server fills this small table from the events in
ClickHouse, while it takes new events and answers queries. Weekly users and retention are as
slow as before until its log says `weekly users and retention are fast from now on`. If it is
stopped, it goes on with the next start.

**From a version without `KEEP_MONTHS`:** ClickHouse now deletes its log of queries after a week. It
sets the old log aside and never deletes it, so do that once:

```bash
docker compose exec clickhouse clickhouse-client -u meltedfunnel --password meltedfunnel \
  -q 'DROP TABLE IF EXISTS system.query_log_0'
```

The upgrade notes for older versions are in the write-ups of [step 4](step-4/README.md#upgrading) and
[step 5](step-5/README.md#upgrading). Step 4 also says what to do [when copying to ClickHouse
stops](step-4/README.md#when-copying-stops).

## Watch it

```bash
docker compose --profile observability up -d --build
```

Open [the Grafana dashboard](http://localhost:3000/d/meltedfunnel-run). It shows load,
latency, the activity of both databases and container resources on one time axis. This profile
mounts the Docker socket, so use it only on your own machine.

For full-size benchmarks, give Docker about 26 GB of memory: Postgres and ClickHouse may
use 8 GB each.
