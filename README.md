# fare-wallet-ledger

This is the backend for fares and payments in a ride-hailing app. It is written in Go. It has two parts:

- versioned pricing with live surge;
  - Versioned pricing: each change to the price rules is saved as a new version.
  - Surge: prices go up when demand is high.
- a charge lifecycle (authorize, capture, void, refund, payout) over gRPC and REST.
  - Charge lifecycle: the steps one payment goes through.
  - Authorize: hold the money. Capture: take the held money. Void: cancel the hold.
  - Refund: give money back. Payout: pay the driver.

Both parts use one wallet ledger. The ledger is stored in Postgres.

- The ledger is **double-entry**. Every money movement is written as two or more
  lines that add up to zero. Money leaves one account and enters another.
- Writes are **idempotent**. Sending the same request twice has the same effect
  as sending it once.
- History is **append-only**. We only add new rows. We never change or delete old rows.

Events go to **Kafka** (a message system that other services read from).
They go through a **transactional outbox**:

- The service writes the event into an "outbox" table in the database.
- It does this in the same database transaction as the money change.
- So the event is saved if and only if the money change is saved.
- A separate process then sends the saved events to Kafka.

Events are encoded as **Protobuf** (a compact binary format). Their formats are
registered in a **schema registry** (a service that stores the allowed message formats).

## Docs

| Doc | What's in it |
|---|---|
| [docs/design.md](docs/design.md) | ledger model, invariants and where each is enforced, write path, outbox ordering, charge state machine, decisions and trade-offs |
| [docs/benchmarks.md](docs/benchmarks.md) | 50M-entry query tuning (EXPLAIN before/after), k6 load tests for quotes and trips |
| [docs/chaos.md](docs/chaos.md) | fault injection (SIGKILL, DB freeze, failover, Kafka kill) and the five bugs it found |
| [docs/reconciliation.md](docs/reconciliation.md) | nightly matching against a simulated processor file, drift, auto-filed issues |

Some words in this table:

- **Invariant:** a rule that must always be true. For example, "all entries add up to zero".
- **Trade-off:** a choice where you gain one thing and lose another.
- **State machine:** a fixed list of states, and the allowed moves between them.
- **k6:** a load-testing tool. It sends many requests per second.
- **Fault injection:** breaking things on purpose (killing processes, freezing the database) to see what happens.
- **Failover:** when the main database dies, a backup database takes its place.
- **Reconciliation:** comparing our records with the payment processor's records, to find differences.

## Main numbers

All numbers come from one laptop (Ryzen 9 7845HX, 16 GB, Docker Desktop on WSL2).
k6 ran on the same machine.

- **Queries at 50M entries.**
  - The `platform_revenue` balance query went from 1,272 ms to 0.02 ms.
  - This used a covering index and balance checkpoints.
    - Covering index: an index that holds every column the query needs, so the table itself is not read.
    - Balance checkpoint: a saved balance at a point in time. Later we only add the entries after it.
  - One day's totals went from 859 ms to 51 ms. This used a **BRIN** index (a very small index that stores the value range of each block of rows).
  - Monthly partitioning (splitting the table into one table per month) was measured and rejected.
- **Trips** (quote → authorize → capture).
  - With one revenue account: it hit its limit at ~170/s. The cause was a **hot row lock**: every trip had to lock the same database row, so trips waited in line.
  - With 16 shards (the revenue account split into 16 accounts): 800/s at p99 ~21 ms.
    - **p99:** 99% of requests were faster than this time.
  - The top limit is ~1,390/s. We have not profiled it yet (measured where the time goes).
- **Quotes** at 1000/s:
  - With the in-process rule cache: p50/p99 were 0.87/2.86 ms.
  - Without it: 1.00/4.07 ms.
  - From 2000/s and up, p99 is 17–30 ms.
  - The time is spent outside the handler (the function that handles the request). We have not solved this yet.
- **Chaos.** 24 clients ran trips while we broke things. The clients retry when a call fails.
  - With sync replication and a durable broker, every run passed every invariant:
    - **Sync (synchronous) replication:** the database waits until the backup copy also has the write before it says "done".
    - **Durable broker:** Kafka saves messages to disk before it says "received".
    - Results: no double charges, no lost acknowledgements, and the books balanced.
    - **Acknowledgement:** the server told the client "success".
  - **Async (asynchronous) replication** (the database says "done" before the backup has the write) lost 1,431 acknowledged operations in one failover.
- **Reconciliation.** We ran it for six nights on the 50M database.
  - It found all 311 breaks (differences) we added on purpose.
  - It had no false positives (it never reported a difference that was not real).
  - It took ~3 s per night.

## Run it

You only need Docker. Go runs inside a container. If you have Go 1.26+ installed
locally, put `GO=go` in front of the commands.

Generated output (benchmarks, load tests, chaos, reconciliation) goes to `out/`.
Git ignores this folder.

```sh
make test       # Postgres, Redpanda and Redis in Docker; all tests with -race
make run        # ledger API on :8080
make fared      # fare + payments: gRPC :9090, REST :8081
make relay      # outbox → Kafka topic ledger.entry_posted
make projector  # Kafka → balance_projection table
make maint      # refreshes balance checkpoints
make bench      # 50M-entry database, EXPLAIN ANALYZE before/after (~15 min, ~15 GB)
make loadtest SCENARIO=trips NAME=trips-800 ARGS="RATE=800 DURATION=30s"
make chaos SCENARIO=failover-sync
make recon DATE=2026-12-15
make recon-bench   # reconcile 6 days of the 50M benchmark database
```

The commands below show idempotency.

- Send the same request again.
- It returns 200 with `Idempotent-Replayed: true`.
- The balance stays at 1500. The money was not added twice.

```sh
W=$(curl -s -XPOST localhost:8080/v1/accounts -d '{"kind":"rider_wallet","currency":"USD"}' | jq -r .id)
C=$(curl -s -XPOST localhost:8080/v1/accounts -d '{"kind":"processor_clearing","currency":"USD","allow_negative":true}' | jq -r .id)
curl -i -XPOST localhost:8080/v1/transfers -H 'Idempotency-Key: topup-1' \
  -d '{"kind":"topup","currency":"USD","legs":[{"account_id":"'$W'","amount":1500},{"account_id":"'$C'","amount":-1500}]}'
curl -s localhost:8080/v1/accounts/$W/balance
```

## Layout

```
cmd/            one binary each: ledgerd, fared, outbox-relay, balance-projector,
                ledger-maint, ledger-bench, chaos, reconcile, processor-sim
internal/
  ledger/       posting, idempotency, locking, balances and checkpoints
  db/           embedded SQL migrations + advisory-locked runner
  outbox/       shard-locked relay to Kafka
  events/       Protobuf + schema-registry codec
  projector/    idempotent Kafka consumer
  pricing/      fare math, versioned rules, LISTEN/NOTIFY cache, Redis surge + quotes
  payments/     charge state machine and payouts
  grpcapi/      gRPC services, REST gateway, error mapping
  httpapi/      ledger JSON API
  recon/        reconciliation: load, match, report, file issues; procsim simulator
proto/          API and event schemas (source of truth); gen/ is generated
loadtest/       k6 scenarios
chaos/          primary+standby stack and fault script
```

Some words in this layout:

- **Relay:** the process that reads the outbox table and sends events to Kafka.
- **Projector:** the process that reads events from Kafka and keeps a balance table up to date.
- **Advisory lock:** a lock in Postgres that the app chooses to use. Postgres does not lock any table by itself here.

## How we test that it is correct

The tests run against real Postgres and Redpanda (a Kafka-compatible message system).
They run with the Go race detector (a tool that finds code where two threads touch the same data unsafely).
The most important tests:

| Test | Claim |
|---|---|
| `TestConcurrentDuplicateDeliveries` | 50 simultaneous copies of one request → exactly 1 write |
| `TestConcurrentSpendsNeverOverdraw` | 100 concurrent $0.30 spends on $10.00 → exactly 33 succeed |
| `TestLedgerMatchesModel` | property test: random transfers and retries match an in-memory model |
| `TestDatabaseGuards` | Postgres itself rejects unbalanced commits and any UPDATE/DELETE of entries |
| `TestRelayPreservesPerAccountOrder` | 4 relay workers: every entry published once, in order per account |
| `TestCrashAfterProduceIsAbsorbedByProjector` | relay crashes after the Kafka ack → every event lands twice, and the projection still equals the ledger |
| `TestCaptureVoidRace` | concurrent captures and voids → one terminal state per charge, holds empty |
| `TestCheckpointDuringInFlightTransfer` | a checkpoint taken during an uncommitted transfer loses nothing |
| `TestMatchFindsExactlyWhatWasInjected` | property test: reconciliation finds exactly the injected discrepancies |

Some words in this table:

- **Property test:** the test makes many random inputs and checks that a rule holds for all of them.
- **Absorbed:** the projector receives the duplicate events and safely ignores the extra copies.
- **Terminal state:** a final state. The charge cannot move after it.

**Mutation checks.** I did this for ten of the safety mechanisms:

1. I removed the mechanism on purpose.
2. I saw a test fail.
3. I put the mechanism back.

The mechanisms include:

- the account row lock;
- shard locks in the relay;
- projector dedup (removing duplicate events);
- the charge row lock;
- the checkpoint boundary;
- the migration lock.

For example, without the account lock, 52–54 of the 100 spends succeed.
The correct number is 33.

## Use of AI tools

Claude Code wrote the first version of every milestone. Each version was checked in
these ways:

- with the integration tests and mutation checks above;
- by running the live services by hand;
- for benchmarks: the numbers come from the tools' own output. They were also checked against changes in the query plan;
- for chaos: each fix had a failing run before it and a passing re-run after it;
- for reconciliation: the results were compared with the simulator's answer key.

The AI suggested two explanations. Both were tested and rejected:

- that request logging caused the slow quote p99 tail;
- a first checkpoint design. Its argument for why it was correct was wrong.

There was also a bug in the test harness (the test setup scripts).
The chaos script restarted the primary database that we had killed.
This was caught by checking which database node the verifier read from.
It was not taken as proof that "sync replication loses data".
