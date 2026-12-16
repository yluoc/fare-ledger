# Chaos testing (M5)

The question: when processes crash, the database stalls or fails over, and
Kafka restarts in the middle of live traffic, does any rider pay twice, does
any acknowledged write disappear, and do the read models stay correct?

Short answer: with the configuration this repo now ships (synchronous
replication, a durable broker, a fenced old primary), **every fault run passed
every check. Across 115,543 trips in six fault runs (2,205 retried calls),
there was not one double charge and not one lost acknowledgement.**

Getting there took five fixes, all found by these runs (crashes and stalls
found nothing; startup, Kafka restarts and failover each found something). Two configurations that are easy
to end up with (asynchronous replication; Redpanda's dev-mode write caching)
lose acknowledged data. The runs below show exactly how much.

## How it works

`make chaos SCENARIO=<name>` runs [chaos/run.sh](../chaos/run.sh):

1. Starts a separate compose project ([chaos/docker-compose.yml](../chaos/docker-compose.yml)):
   - a Postgres 16 primary and a streaming standby (`pg_basebackup`, a
     replication slot, synchronous unless the scenario says otherwise);
   - Redpanda, Redis;
   - `fared`, `outbox-relay` and `balance-projector`, each with
     `restart: always`.

   The services connect with
   `host=pg-primary,pg-standby … target_session_attrs=read-write`, so after a
   promotion they find the new primary by themselves.
2. Starts the workload, `chaos workload` ([cmd/chaos](../cmd/chaos)).
   - 24 clients, each with its own funded wallet and driver, run trips over
     gRPC for 60–90 s: quote → authorize → capture (10% void), plus some
     refunds and driver payouts.
   - The clients behave the way a careful production client should:
     - each call has a 3 s timeout;
     - transient errors (`Unavailable`, `DeadlineExceeded`, `Internal`, …)
       are retried with backoff, using **the same idempotency key and the
       same body**, for up to 90 s;
     - business errors are final.
   - Every trip is logged with what the client *believes* happened.
3. Injects faults with plain `docker kill` / `pause` / `rm` while the
   workload runs.
4. Restarts whatever is down and runs `chaos verify`. The verifier waits for
   the relay and projector to catch up, then checks:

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

The verifier exits non-zero on any violation and writes
`out/chaos/<scenario>.{txt,json}`. The fault timeline is in
`out/chaos/<scenario>-faults.log`.

## Results

Each line is one run on the laptop from [benchmarks.md](benchmarks.md). The
whole stack, the workload included, runs on that one machine.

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

Kafka being down never reached clients: payments commit to Postgres and the
outbox, and the relay catches up afterwards. Trip counts differ between runs
mostly because the faults slow the clients down; the machine was also
running other work.

The 42.5 s outage in `everything` came from fared being SIGKILLed five times
in 30 s while the failover was in progress. That pattern fits Docker's
restart backoff, which doubles the delay while a container keeps dying
within 10 s of starting, plus requests hanging on connections to the dead
primary. It was not profiled further. Each call kept retrying with its own
idempotency key and none of them double-applied.

## What the runs found

### 1. Migrations deadlocked when replicas started together

The first stack start had three services migrating a fresh database at once.
The waiting migrators sat in `SELECT pg_advisory_lock()`. A blocked statement
holds a snapshot, and migration 0004's `CREATE INDEX CONCURRENTLY` (in the
lock holder) waits for every older snapshot. Each side waited for the other
until Postgres cancelled one as a deadlock, sometimes the index build, which
left an **INVALID index**. On the next start `IF NOT EXISTS` would have
skipped that index and recorded the migration as done, so the broken index
would have become permanent.

Fixes in [migrate.go](../internal/db/migrate.go):

- Waiters now poll `pg_try_advisory_lock`, so they hold no snapshot between
  polls.
- A no-transaction migration refuses to run or record itself while an
  invalid index exists.

`TestConcurrentMigratorsOnEmptyDatabase` failed on 3 of 3 runs before the fix
and passed on 5 of 5 after. Any deploy that starts several replicas against
a new environment would have hit this.

### 2. The projector could not keep up with synchronous replication

The projector committed one transaction per entry. With synchronous
replication every commit waits for the standby, so it applied a few hundred
entries/s while the ledger wrote ~2,700/s. The baseline run ended 46,782
entries behind. It now applies each Kafka poll in one transaction (dedup is
still per entry, inside the transaction). It now keeps pace: 0.06 s behind
at the end of the baseline run, and caught up within 4 s of the faults
stopping in the failover runs (35 s in `everything`).
`TestApplyBatchDeduplicates` covers duplicates within and across batches.

### 3. Redpanda in dev mode loses acknowledged records

`--mode=dev-container` (what the dev stack uses) enables
`--unsafe-bypass-fsync` and `write_caching_default`. With these on, Redpanda
answers `acks=all` before the data is on disk. After a SIGKILL, every
partition had lost its tail: records the relay had seen acknowledged, and had
therefore marked published.

Two things then went wrong:

- **Lost events.** In `kafka-unsafe`, 210 ledger entries never reached Kafka
  for good, and 133 of them never reached the projector.
- **A projector crash loop.** franz-go reports the gap as `ErrDataLoss`. The
  projector treated every fetch error as fatal and exited. On restart its
  committed offset was past the new end of the log, so it hit the same error
  again, forever. That is what the first `kafka-restart` run showed: Kafka
  had every surviving event, and the projector applied none of them.

Fixes:

- **Broker:** the chaos stack runs Redpanda with fsync on and write caching
  off (`chaos/redpanda-durable.yaml`). `kafka-restart` then loses nothing.
  In production: replication factor 3, `acks=all` (the relay already uses
  it), `min.insync.replicas=2`, and no write caching on ledger topics.
- **Projector:** on `ErrDataLoss` it logs an ERROR naming the partition and
  offsets, then keeps consuming. The client has already reset to the valid
  end of the log.
- **Repair:** `outbox-relay republish -since <window>` marks outbox rows
  published in the window as unpublished. The relay re-sends them and the
  projector's dedup absorbs everything that wasn't lost. In `kafka-unsafe`
  the verifier failed before the repair and passed after it, with 160,067
  duplicates absorbed. Cost: re-sent events arrive after newer events of the
  same account. The projector only sums, so it doesn't care, but a consumer
  that needs order must sort by entry ID.

The outbox is what makes this repair possible: Kafka cannot say what it
lost, but the database still has every event.

### 4. Asynchronous failover loses acknowledged money movements

Both failover scenarios make the standby fall 3 s behind (`docker pause`),
SIGKILL the primary, then promote the standby. That is the moment a real
primary is most likely to die: during a network blip or disk stall.

- **Synchronous** (`synchronous_standby_names='*'`): commits stalled for the
  3 s, because each waits for the standby, and **nothing acknowledged was
  lost**.
- **Asynchronous** (the Postgres default) kept acknowledging, and the
  promotion discarded those 3 s. Results:
  - 1,431 acknowledged operations missing;
  - 1,418 authorizations gone;
  - captures the rider's app showed as paid are back to `authorized`;
  - 10 charges left holding rider money with no client that knows of them;
  - 11 captures rejected with `CHARGE_NOT_FOUND` for charges the client had
    seen authorized.
- **Entry IDs were re-issued.** The promoted standby re-issued entry IDs that
  belonged to lost entries, and those entries had already been published.
  Kafka therefore held two different entries under one ID, and the
  projector's dedup by entry ID silently dropped the new, real one (101
  entries never applied). The event schema calls `entry_id` unique. That
  holds only while no committed write is ever lost.
- **No double charges.** Even in this run, `no_double_charges`,
  `holds_match_open_charges` and `books_balance` passed. Losing a suffix of
  history leaves a consistent but older ledger. The damage is to clients'
  knowledge, not to the arithmetic.

With no lag (`failover-async-nolag`), async lost nothing in that run. On one
machine the standby is milliseconds behind, so the loss window is small but
real. A payments ledger should not depend on that window.

**Decision:** synchronous replication. Cost: one extra network round trip
per commit, and with a single standby, writes stop if the standby is down.
Production should run two standbys with `ANY 1 (s1, s2)` so either one can fail.

Hardening not done: the projector could deduplicate by
`(transaction_id, entry_id)`; transaction IDs are random UUIDs and are never
re-issued. It wasn't done because after a lossy failover the projection
already holds phantom amounts from the lost entries and has to be rebuilt
anyway. M6's reconciliation is what should detect that.

### 5. A killed primary came back, giving two primaries

The first failover runs failed on every check, even with synchronous
replication. The cause was the harness, but the hazard is real. After the
faults, the script ran `docker compose start fared relay projector`, and
compose also starts dependencies. Through `fared → pg-standby → pg-primary`
it restarted the killed primary as a writable primary with pre-failover
data. The DSN lists `pg-primary` first, so the verifier and every service
that reconnected went to the stale node.

`target_session_attrs=read-write` does not prevent this: both nodes are
read-write. **The old primary must be fenced.** The harness now removes it
before promoting the standby. In production a failover manager does this
with a leader lock (Patroni and etcd), and a failed primary rejoins only as
a standby, after `pg_rewind`.

## What this does not cover

- **Network partitions** between the services and Postgres (as opposed to a
  frozen Postgres). Docker Desktop has no `tc netem` without extra
  privileges.
- **Losing Redis.** Quotes would be lost; authorize then returns
  `QUOTE_NOT_FOUND` and the rider re-quotes. No money is at risk, and that
  is not demonstrated here.
- **A multi-node Kafka cluster** and the `min.insync.replicas` behaviour
  claimed above.
- **Automated failover.** The harness promotes by hand. The time a failover
  manager takes to detect the failure adds to the outage.

## Reproducing

```sh
make chaos SCENARIO=failover-sync            # ~2.5 min; any scenario name from the table
make chaos SCENARIO=everything DURATION=90
```

Needs Docker only. The stack is torn down afterwards (`KEEP=1` keeps it for
inspection).
