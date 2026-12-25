# Chaos testing (M5)

**Chaos testing** means breaking parts of the system on purpose while it runs,
to see if it still behaves correctly.

The question we want to answer:

- Processes crash. The database freezes or fails over. Kafka restarts. All of this happens during live traffic.
- **Failover:** the main database (the **primary**) dies, and a backup copy (the **standby**) becomes the new primary.
- In these cases:
  - Does any rider pay twice?
  - Does any acknowledged write disappear? (**Acknowledged** means the server told the client "success".)
  - Do the read models stay correct? (**Read model:** a separate table built from the events, used for reading, like the balance table.)

**Short answer.** This repo now ships with this setup:

- synchronous replication (the primary waits until the standby has each write before it says "done");
- a durable broker (Kafka saves messages to disk before it says "received");
- a fenced old primary (the old primary is blocked so it cannot accept writes again).

With this setup, **every fault run passed every check. Across 115,543 trips in six
fault runs (2,205 retried calls), there was not one double charge and not one
lost acknowledgement.**

To get there, we needed five fixes. These runs found all five.

- Crashes and stalls found nothing.
- Startup, Kafka restarts and failover each found something.

Two setups are easy to end up with by accident, and both lose acknowledged data:

- asynchronous replication (the primary says "done" before the standby has the write);
- Redpanda's dev-mode write caching (Redpanda keeps writes in memory and says "received" before they are on disk).

The runs below show exactly how much data they lose.

## How it works

`make chaos SCENARIO=<name>` runs [chaos/run.sh](../chaos/run.sh). It does these steps:

1. It starts a separate compose project ([chaos/docker-compose.yml](../chaos/docker-compose.yml)). This contains:
   - a Postgres 16 primary and a streaming standby (`pg_basebackup`, a
     replication slot, synchronous unless the scenario says otherwise);
     - **Streaming standby:** a copy of the database that receives every change from the primary as it happens.
   - Redpanda (a Kafka-compatible message system), Redis;
   - `fared`, `outbox-relay` and `balance-projector`, each with
     `restart: always`.

   The services connect with
   `host=pg-primary,pg-standby … target_session_attrs=read-write`.
   This means: try both hosts, and use the one that accepts writes.
   So after a promotion (the standby becomes the primary), the services find the new primary by themselves.
2. It starts the workload, `chaos workload` ([cmd/chaos](../cmd/chaos)).
   - There are 24 clients. Each client has its own wallet with money in it, and its own driver.
   - The clients run trips over gRPC for 60–90 s: quote → authorize → capture (10% void).
     They also do some refunds and driver payouts.
   - The clients act the way a careful real (production) client should:
     - each call has a 3 s timeout;
     - temporary errors (`Unavailable`, `DeadlineExceeded`, `Internal`, …)
       are retried with backoff (waiting a bit longer before each new try). The retry uses **the same idempotency key and the
       same body**, for up to 90 s;
       - **Idempotency key:** an ID sent with the request. If the server sees the same key again, it does not do the work twice.
     - business errors are final. They are not retried.
   - Every trip is logged together with what the client *believes* happened.
3. It injects faults (breaks things) with plain `docker kill` / `pause` / `rm` while the
   workload runs.
4. It restarts whatever is down and runs `chaos verify`.
   - The verifier first waits for the relay and the projector to catch up.
     - **Relay:** reads the outbox table and sends events to Kafka.
     - **Projector:** reads events from Kafka and updates the balance table.
   - Then it runs these checks:

| Check | Claim |
|---|---|
| `acknowledged_writes_durable` | every call the client saw succeed is in the database with the same values |
| `rejections_are_final` | a call the server rejected left no trace |
| `no_phantom_charges` | every charge belongs to a trip the client attempted |
| `no_double_charges` | each wallet's ledger balance = funding − captured − open holds + refunds (expected side computed from `charges`/`refunds` rows, not from ledger entries) |
| `holds_match_open_charges` | each hold account holds exactly its open charges |
| `drivers_paid_exactly` | each driver's balance = Σ(fare − commission) over captures − payouts, recomputed with the fare formula |
| `books_balance` | all entries sum to 0; no transaction is unbalanced |
| `outbox_drained` | every outbox row got published |
| `projection_matches_ledger` | the projector applied every entry exactly once, and nothing that isn't in the ledger |
| `kafka_has_no_phantom_events` | every event on the topic is an entry that exists |
| `kafka_has_every_entry` | every ledger entry reached the topic |

("Phantom" in this table means something that exists but should not, because no real action created it.)

If any check fails, the verifier exits with a non-zero code. It writes its results to
`out/chaos/<scenario>.{txt,json}`. The list of faults and their times is in
`out/chaos/<scenario>-faults.log`.

## Results

Each line in the table is one run. All runs used the laptop from [benchmarks.md](benchmarks.md).
The whole system, including the workload, runs on that one machine.

| Scenario | Faults | Trips | Result | Kafka dups absorbed | Worst outage a client rode out |
|---|---|---:|---|---:|---:|
| baseline | none | 19,805 | **pass** | 0 | (none) |
| app-crash | SIGKILL fared/relay/projector every 3–8 s | 15,292 | **pass** | 29 | 4.0 s |
| db-stall | primary frozen (`docker pause`) 5 s of every 15 | 13,356 | **pass** | 0 | 2.2 s |
| kafka-restart | Redpanda SIGKILLed for 5 s, twice | 21,421 | **pass** | 0 | 0 (clients never noticed) |
| failover-sync | standby lags 3 s, primary SIGKILLed, standby promoted | 22,944 | **pass** | 0 | 7.5 s |
| everything | all of the above at once, failover-sync at 2/3, 90 s | 12,400 | **pass** | 215 | 42.5 s |
| failover-async-nolag | primary SIGKILLed with a caught-up async standby | 30,130 | pass | 76 | 5.1 s |
| **failover-async** | as failover-sync, asynchronous replication | 27,657 | **FAIL: 1,431 lost acks** | | 5.1 s |
| **kafka-unsafe** | kafka-restart with Redpanda's dev-mode durability | 29,059 | **FAIL: 210 events lost**; pass after repair | 160,067 | 0 |

How to read the columns:

- **Kafka dups absorbed:** duplicate events from Kafka that the projector received and safely ignored.
- **Worst outage a client rode out:** the longest time a client could not get a successful answer, but kept retrying and then succeeded.
- **SIGKILL:** a signal that stops a process at once. The process gets no chance to clean up.
- **Lag:** how far the standby is behind the primary.

Notes on the results:

- When Kafka was down, clients never saw it.
  - Payments are saved (committed) to Postgres and to the outbox.
  - The relay catches up later.
- The number of trips is different in each run. This is mostly because the faults slow the clients down. The machine was also running other work.

The 42.5 s outage in `everything`:

- fared was SIGKILLed five times in 30 s, while the failover was happening.
- This fits Docker's restart backoff. If a container keeps dying within 10 s of starting, Docker doubles the wait before each restart.
- Requests also hung on connections to the dead primary.
- We did not profile it further (measure exactly where the time went).
- Each call kept retrying with its own idempotency key. None of them was applied twice.

## What the runs found

### 1. Migrations deadlocked when replicas started together

A **deadlock** is when two tasks each wait for the other, so neither can move.
A **migration** is a script that changes the database structure.

What happened:

- On the first start, three services tried to migrate a new, empty database at the same time.
- The services that were waiting sat inside `SELECT pg_advisory_lock()`.
  (An **advisory lock** is a lock in Postgres that the app chooses to use.)
- A blocked statement holds a **snapshot** (a fixed view of the data at one moment).
- The service holding the lock ran migration 0004. It uses `CREATE INDEX CONCURRENTLY`. This command waits for every older snapshot to finish.
- So each side waited for the other.
- Postgres then saw a deadlock and cancelled one side. Sometimes it cancelled the index build. That left an **INVALID index** (a broken index).
- On the next start, `IF NOT EXISTS` would have skipped that index, because it already existed. The migration would have been recorded as done.
- So the broken index would have stayed forever.

Fixes in [migrate.go](../internal/db/migrate.go):

- Waiting services now poll `pg_try_advisory_lock` (try again and again). So they hold no snapshot between tries.
- A no-transaction migration (a migration that does not run inside a transaction) now refuses to run, or to mark itself done, while an invalid index exists.

`TestConcurrentMigratorsOnEmptyDatabase` failed on 3 of 3 runs before the fix.
It passed on 5 of 5 runs after the fix.
Any deploy that starts several replicas (copies of a service) on a new environment would have hit this bug.

### 2. The projector could not keep up with synchronous replication

The problem:

- The projector committed one transaction per entry.
- With synchronous replication, every commit waits for the standby.
- So the projector applied only a few hundred entries/s, while the ledger wrote ~2,700/s.
- At the end of the baseline run, it was 46,782 entries behind.

The fix:

- The projector now applies all entries from one Kafka poll (one fetch of messages) in one transaction.
- Dedup (removing duplicates) still happens per entry, inside the transaction.

The result: it now keeps up.

- It was 0.06 s behind at the end of the baseline run.
- In the failover runs, it caught up within 4 s after the faults stopped (35 s in `everything`).

`TestApplyBatchDeduplicates` tests duplicates inside one batch and across batches.

### 3. Redpanda in dev mode loses acknowledged records

`--mode=dev-container` is what the dev setup uses. It turns on
`--unsafe-bypass-fsync` and `write_caching_default`.

- **fsync:** the call that forces data onto the disk. "Bypass fsync" means this step is skipped.
- With these settings on, Redpanda answers `acks=all` before the data is on disk.
  (`acks=all` normally means "all copies have the data".)
- After a SIGKILL, every **partition** (one part of a Kafka topic) had lost its last records.
  The relay had already seen these records acknowledged. So it had marked them as published.

Two things then went wrong:

- **Lost events.** In `kafka-unsafe`, 210 ledger entries were lost from Kafka
  for good (they never came back). 133 of them never reached the projector.
- **The projector crashed again and again.**
  - franz-go (the Kafka client library) reports the gap as `ErrDataLoss`.
  - The projector treated every fetch error as fatal, so it exited.
  - When it restarted, its saved **offset** (its position in the log) was past the new end of the log.
  - So it hit the same error again, forever.
  - The first `kafka-restart` run showed exactly this: Kafka had every event that survived, but the projector applied none of them.

Fixes:

- **Broker:** the chaos setup runs Redpanda with fsync on and write caching
  off (`chaos/redpanda-durable.yaml`). With this, `kafka-restart` loses nothing.
  For production, use:
  - replication factor 3 (each record is stored on 3 brokers);
  - `acks=all` (the relay already uses it);
  - `min.insync.replicas=2` (a write succeeds only when at least 2 copies have it);
  - no write caching on ledger topics.
- **Projector:** on `ErrDataLoss`, it logs an ERROR that names the partition and the
  offsets. Then it keeps reading. The client library has already moved back to the valid
  end of the log.
- **Repair:** `outbox-relay republish -since <window>` takes the outbox rows that were
  published in that time window and marks them as unpublished again.
  - The relay sends them again.
  - The projector's dedup ignores every event it already had (everything that was not lost).
  - In `kafka-unsafe`, the verifier failed before the repair and passed after it. 160,067 duplicates were safely ignored.
  - The cost: re-sent events arrive after newer events of the same account.
    The projector only adds numbers up, so order does not matter to it.
    But a consumer that needs the correct order must sort by entry ID.

The outbox is what makes this repair possible. Kafka cannot tell you what it
lost. But the database still has every event.

### 4. Asynchronous failover loses acknowledged money movements

Both failover scenarios do these steps:

1. Make the standby fall 3 s behind (`docker pause`).
2. SIGKILL the primary.
3. Promote the standby (make it the new primary).

This is the moment when a real primary is most likely to die: during a short network problem or a slow disk.

- **Synchronous** (`synchronous_standby_names='*'`):
  - Commits stopped for the 3 s, because each commit waits for the standby.
  - **Nothing acknowledged was lost.**
- **Asynchronous** (the Postgres default):
  - The primary kept acknowledging writes. The promotion then threw away those 3 s of writes.
  - Results:
    - 1,431 acknowledged operations missing;
    - 1,418 authorizations gone;
    - captures that the rider's app showed as paid are back to `authorized`;
    - 10 charges still hold rider money, and no client knows about them;
    - 11 captures were rejected with `CHARGE_NOT_FOUND`, for charges the client had
      seen as authorized.
- **Entry IDs were given out again.**
  - The promoted standby gave out entry IDs again. These IDs belonged to the lost entries.
  - Those lost entries had already been published to Kafka.
  - So Kafka had two different entries with the same ID.
  - The projector removes duplicates by entry ID. So it silently dropped the new, real entry (101 entries were never applied).
  - The event schema says `entry_id` is unique. That is true only if no committed write is ever lost.
- **No double charges.**
  - Even in this run, `no_double_charges`, `holds_match_open_charges` and `books_balance` passed.
  - Losing the latest part of the history leaves a ledger that is consistent, but older.
  - The damage is to what clients know. The math is still correct.

With no lag (`failover-async-nolag`), async lost nothing in that run.
On one machine, the standby is only milliseconds behind. So the window for losing data is small, but it is real.
A payments ledger should not depend on that window.

**Decision:** synchronous replication.

- Cost: one extra network round trip for each commit.
- Also, with only one standby, writes stop if the standby is down.
- Production should run two standbys with `ANY 1 (s1, s2)`. Then either one can fail.

Extra protection we did not add:

- The projector could remove duplicates by `(transaction_id, entry_id)`.
  Transaction IDs are random UUIDs, and they are never given out again.
- We did not do it for this reason: after a failover that loses data, the projection
  already holds wrong ("phantom") amounts from the lost entries. It has to be rebuilt
  anyway.
- M6's reconciliation is what should find that problem.

### 5. A killed primary came back, giving two primaries

Having two primaries at once is called **split brain**. Both accept writes, and their data goes apart.

What happened:

- The first failover runs failed on every check, even with synchronous replication.
- The cause was a bug in the harness (our test scripts). But the danger is real.
- After the faults, the script ran `docker compose start fared relay projector`.
  Compose also starts the services these depend on.
- Through the chain `fared → pg-standby → pg-primary`, it restarted the killed primary.
  The old primary came back as a writable primary, with the data from before the failover.
- The DSN (the database connection string) lists `pg-primary` first. So the verifier, and every service
  that reconnected, went to the old node with out-of-date data.

`target_session_attrs=read-write` does not stop this, because both nodes accept writes.

**The old primary must be fenced** (blocked so it cannot accept writes).

- The harness now removes the old primary before it promotes the standby.
- In production, a failover manager does this with a leader lock (Patroni and etcd).
  Only the node holding the lock can be primary.
- A failed primary comes back only as a standby, after `pg_rewind` (a Postgres tool that makes its data match the new primary again).

## What this does not cover

- **Network partitions** between the services and Postgres. (A network partition means the network between them is cut, but Postgres is still running. This is different from a frozen Postgres.)
  Docker Desktop has no `tc netem` (a tool to simulate network problems) without extra
  permissions.
- **Losing Redis.**
  - Quotes would be lost.
  - Authorize would then return `QUOTE_NOT_FOUND`, and the rider asks for a new quote.
  - No money is at risk. But this is not shown by a test here.
- **A Kafka cluster with several nodes**, and the `min.insync.replicas` behaviour
  described above.
- **Automatic failover.** The harness promotes the standby by hand. In real life, a failover
  manager needs some time to notice the failure. That time adds to the outage.

## Reproducing

```sh
make chaos SCENARIO=failover-sync            # ~2.5 min; any scenario name from the table
make chaos SCENARIO=everything DURATION=90
```

You only need Docker. The test setup is removed afterwards (`KEEP=1` keeps it so you
can look at it).
