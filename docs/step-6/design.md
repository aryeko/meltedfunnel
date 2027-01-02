# Step 6 design: sharding and replication

Dec 28, 2026 · Arye

Step 6 gives ClickHouse a second copy of all events first, and splits them over two shards only if one node turns out too slow at 300M events. Copies are already justified: today, one lost ClickHouse node means no charts, and events older than five weeks are gone. Shards are not justified yet.

## Choices

Arye decided all six on December 28, 2026, as recommended.

| # | Question | Recommended | Alternative | Main trade-off |
| --- | --- | --- | --- | --- |
| C1 | What gets built, and in which order? | Copies first. Shards only if one node misses 1 s for a single query at 300M events | Build both at once | Each gain is measured alone, but shards may turn out not to be needed |
| C2 | Which node may be lost? | Any ClickHouse node. Postgres stays a single server | Also give Postgres a standby | Charts and history survive. If Postgres is down, new events are not accepted until it is back |
| C3 | When does a batch count as copied? | When every running copy has it on disk | As soon as one copy has it | A failure delays charts for some seconds, but a later loss of one node loses nothing |
| C4 | What decides an event’s shard? | A hash of project and `distinct_id`, as in PostHog | The project alone | Even load and faster queries for big projects, but every query needs all shards |
| C5 | How is a shard added later? | Write all events again into a new layout, check it, then switch | Cut the data into many small buckets and move some | Simple and easy to check, but needs disk for both layouts and stops charts from updating meanwhile |
| C6 | Which test data and machines? | 300M events written straight into ClickHouse, every node a container on the main Mac | Real separate machines | Free and repeatable, but all nodes share one disk, one memory bus and no real network |

## Evidence

The rule is to add a technology only after a benchmark shows the need. Two of the four possible reasons are proven.

| Reason to go past one node | What was measured | Proven? |
| --- | --- | --- |
| Losing a node | With ClickHouse down there are no charts ([step 4](https://github.com/aryeko/meltedfunnel/blob/main/docs/step-4/README.md)). After five weeks it holds the only copy of the events | **Yes**, for copies |
| Many heavy queries at once | Four funnels at once at 100M events: p99 1.7 s with three steps, up to 5.1 s with more ([step 5](https://github.com/aryeko/meltedfunnel/blob/main/docs/step-5/README.md)) | **Yes**, for more CPU. Copies or a bigger node may be enough |
| One query on too much data | At 100M events every query passes alone. The slowest p99 is 0.68 s, for retention | **Not yet**. The 300M run decides |
| Too many events per second | Ingest holds 25,600 per second. The [load estimate](https://github.com/aryeko/meltedfunnel/blob/main/docs/system-design.md) for 100,000 daily users peaks at 579 | **No**. This limit is in Postgres, and ClickHouse shards would not raise it |

The second row is why copies come first. Each copy has all events, so it can answer whole queries by itself. Two copies can share four funnels between them without splitting any data.

## How it works

A copy (ClickHouse says replica) holds the same events as its twin. A shard holds a different part of them. The full layout has two shards with two copies each.

```mermaid
flowchart LR
    app["App"] -->|event| pg[("Postgres<br/>rejects repeated events<br/>keeps five weeks")]
    pg -->|new events| worker["Copy worker<br/>about once a second"]
    worker -->|"hash of project and ID"| s1
    worker --> s2
    subgraph s1["Shard 1: half of the IDs"]
        a1[("Copy A")] <--> b1[("Copy B")]
    end
    subgraph s2["Shard 2: the other half"]
        a2[("Copy A")] <--> b2[("Copy B")]
    end
    s1 --> q["Query<br/>one copy of each shard"]
    s2 --> q
    q --> chart["Chart"]
```

Three small [ClickHouse Keeper](https://clickhouse.com/docs/guides/oss/deployment-and-scaling/examples/2-shards-2-replicas) processes record which copy has which data. Three is the minimum that survives losing one. What `ok` promises to an app does not change: the event is committed in Postgres.

**One ClickHouse node stays the default install**, without Keeper. The cluster is a setting for those who need it.

## The challenges

### One person on two shards (C4)

A login links two IDs, and their hashes can point to different shards. In the example, neither shard sees the whole path.

```mermaid
flowchart LR
    subgraph one["Shard 1"]
        e1["anon-7<br/>views a page"]
    end
    subgraph two["Shard 2"]
        e2["dan<br/>signs up, then buys"]
    end
    e1 -->|"grouped by person"| m["One node merges<br/>both parts of dan"]
    e2 -->|"grouped by person"| m
    m --> r["dan: all 3 steps"]
```

- **The answer:** each shard has all links and groups its own events by person. One node then merges the groups and works out the funnel. Today’s queries do this without changes to their logic.
- **Adding up finished funnels from each shard is wrong.** In the test below it found 3,016 full conversions instead of 3,930.
- **The price** is that one node receives a group for every person. The runs show whether that eats up the gain.

**Why not by project?** A query asks about one project. If a project sits on one shard, the other shard cannot help, and the largest project has 27.8% of all test events. Sharding by project suits many small projects, where no query is slow anyway.

**Why not by person?** Then every login would have to move old events between shards. Step 5 chose links to avoid exactly that. PostHog also [shards by a hash of `distinct_id`](https://github.com/PostHog/posthog/blob/master/posthog/models/event/sql.py).

### Not losing the newest events (C3)

By default, ClickHouse reports success [once a single copy has the data](https://clickhouse.com/docs/reference/engines/table-engines/mergetree-family/replication). If that node is lost before its twin catches up, those events are gone from ClickHouse. The worker would believe they were copied.

Sending the batch again does not repair it. Keeper still remembers the batch number, so ClickHouse skips the batch as a repeat. That happened in the test below, without any error.

- **The answer:** the worker waits until every running copy has the batch. If one copy is down, it goes on with the other, which has everything up to then.
- **Apps never wait for this**, because their `ok` comes from Postgres. Only charts are later.
- **Repeated events** are not a sharding problem here. Postgres rejects them before anything is sent to a shard.

### Adding a shard (C5)

ClickHouse [does not move old events to a new shard](https://clickhouse.com/docs/guides/oss/deployment-and-scaling/scaling-clusters) by itself. Without a move, the new shard stays almost empty and old weeks are as slow as before.

1. Pause the copy worker. Postgres keeps accepting events, and charts stop at that moment.
2. Write all events from the old layout into new tables with the new number of shards.
3. Compare counts and `uuid`s for each project and week, as the upgrade in step 4 did.
4. Switch queries and the worker to the new tables. The worker then catches up.
5. Delete the old tables, only after an explicit command.

This works while events fit twice on the disks. Buckets avoid that and move less, but they multiply the number of files and need code for every move. They fit much larger data.

### Postgres stays a single server (C2)

Postgres accepts all events and decides all merges. If it is down, apps get errors and have to send again. If its disk is lost, so are the events that were not copied yet, normally the last second or two, and the projects with their keys.

A standby is a step of its own: it needs a rule for who switches over and how the old server is kept from writing. It must also wait for each commit. Otherwise a batch number could be used twice after a switch, and ClickHouse would skip the second batch. Until then, the backup planned for v1.0 covers a lost disk.

## Checked in a small test cluster

Two shards with two copies each and one Keeper, on ClickHouse 26.8.77.10 in a cloud container, on December 28, 2026. The test used 300,000 made-up events, 20,000 IDs and 6,000 links. It shows behavior only; no speed was measured.

| Question | Result |
| --- | --- |
| Do the funnel and unique people match one node, with links across shards? | Yes, both exactly |
| What if each shard’s finished funnel is added up? | 3,016 full conversions instead of 3,930 |
| Is a batch that is sent twice stored once, on all four nodes? | Yes |
| One shard is down when a batch is sent, and the batch is repeated later | Stored once, nothing missing |
| A batch reached one copy, that copy is lost, and the batch is sent again | **Skipped, 0 of 100 events stored.** With a new batch number, all 100 |
| One copy is down and the insert waits for both | It was still waiting after five minutes. ClickHouse’s own limit is ten |
| One copy is down and someone queries | Full answer from the other copy |
| Both copies of a shard are down | An error. ClickHouse can skip the shard instead, which gives a wrong number that looks right |

The design takes three settings from this: a short limit on waiting for a second copy, never skipping a missing shard, and a longer memory for batch numbers. Copied tables forget those after one hour by default. A worker that was down for longer could store its last batch twice.

## When things go wrong

| Case | What happens |
| --- | --- |
| One ClickHouse node stops | Queries go to its twin. The worker waits briefly, then goes on with the copies that run |
| It comes back | It fetches what it missed from its twin |
| Its disk is lost | An empty node with the same name fetches everything from its twin |
| A whole shard is down | Queries return an error, not a partial number. Copying waits. Events are still accepted |
| One Keeper stops | Nothing changes |
| Two Keepers stop | ClickHouse can still be read, but not written. Copying waits |
| Postgres stops | No new events until it is back. The charts’ data stays in ClickHouse |

## Runs

All layouts except the one-node baseline have the same total hardware. A gain over the bigger node therefore comes from the layout and not from more CPUs.

| Layout | ClickHouse nodes | Used for |
| --- | --- | --- |
| One node | 1 with 4 CPUs and 8 GB, as in step 5 | Baseline |
| Bigger node | 1 with 8 CPUs and 16 GB | The control: is a bigger server enough? |
| Two copies | 2 with 4 CPUs and 8 GB, all events on both | Many queries at once |
| Two shards | 2 with 4 CPUs and 8 GB, half the events on each | One query on much data |
| Full | 4 with 2 CPUs and 4 GB, two shards with two copies. Only if shards are built | Answers and failures, not speed |

| # | Run | Question |
| --- | --- | --- |
| 1 | All queries at 10M on two copies, and on the full layout if shards are built | Are all known answers right? |
| 2 | Four funnels at once at 100M: one node, bigger node, two copies | Do copies fix what fails today? |
| 3 | Every query alone at 300M: one node, then the bigger node | **Does one node fail?** Decides whether runs 4 and 6 happen |
| 4 | Run 3 and four funnels at once, on two shards | How much do shards gain, and what does merging cost? |
| 5 | 12,800 events per second at 10M with 16 query clients on two copies, and on the full layout if shards are built. Stop one ClickHouse node for a minute, later replace one with an empty node, then stop one Keeper | Is anything lost or doubled? How long do queries fail and charts stand still? |
| 6 | From one node to two shards at 300M, while events arrive | How long do charts stand still, and are all events there? |
| 7 | Repeats of run 5 and of the runs that decided something | Is the result stable? |

If C1 is decided the other way, runs 4 and 6 happen in any case.

### What decides

- **Copies stay** if run 5 loses and doubles nothing, ingest p99 stays within 250 ms, and queries work again within 10 s. The four funnels should pass 1 s at p99. If only the bigger node manages that, the write-up says so.
- **Shards stay** if a query misses 1 s at p99 on one node at 300M and passes on two shards, with all answers right.
- **If the bigger node also passes at 300M**, it is the simpler advice for small teams. The write-up says so, and Arye decides whether shards are still worth their extra parts.
- **If one node passes at 300M**, shards are dropped and that result is published.

### Hardware

Everything fits Docker’s 18 CPUs and 26 GB only if Postgres, the server and the load client get less than before. So the baselines are measured again with these limits.

| Container | CPUs | Memory |
| --- | --- | --- |
| ClickHouse, all nodes | 8 | 16 GB |
| Postgres | 2 | 2.5 GB |
| Go server | 3 | 1.5 GB |
| Load client | 2 | 1.75 GB |
| Monitoring | 2 | 2 GB |
| Three Keepers | 1 | 1.5 GB |
| **Total** | **18** | **25.25 GB** |

- **300M events** take about 23 GB per copy, calculated from step 4’s 7.6 GB for 100M. In Postgres they would need about 120 GB, so this load skips Postgres. The generator still works out the known answers.
- **What one Mac can show:** right answers, failures, uneven load, and whether two nodes with their own CPU limits beat one. It cannot show gains from a second disk or the cost of a real network.
- **The main Mac is shared** with the dashboard’s performance runs, so the two take turns. The data volumes of earlier steps are only read or cloned, never changed.

### Smaller decisions

Picked by Claude and easy to change:

- The code stays on its own branch until v1.0 is released, because v1.0 runs on one server.
- Links are stored in full on every node, so no query fetches them from elsewhere.
- The Go server knows all nodes and tries the next one when a node does not answer.
- Grafana gets the state of each node: running, how far behind its twin, and its share of events.

## Predictions

Arye chose on December 28, 2026 to skip the predictions for this step and see the results directly.
The questions stay as a list of what the runs should answer.

| # | Question | Arye | Measured |
| --- | --- | --- | --- |
| P1 | At 300M events on one node, which queries miss 1 s when they run alone, and how slow is the slowest? |  |  |
| P2 | Four funnels at once at 100M take 1.7 s at p99 on one node. What is it with two copies? |  |  |
| P3 | With two shards instead of one node of the same size, how much faster do events per day, the funnel and retention get? Which gains least? |  |  |
| P4 | Two shards with 4 CPUs each against one node with 8: which is faster at 300M, and by how much? |  |  |
| P5 | A ClickHouse node dies at 12,800 events per second with 16 query clients. How long do queries fail, and how long do charts stand still? |  |  |
| P6 | How long does it take to go from one node to two shards at 300M events? |  |  |
