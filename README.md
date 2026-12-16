# fare-wallet-ledger

A ride-hailing fare and payments backend in Go. It has:

- versioned pricing with live surge;
- a charge lifecycle (authorize, capture, void, refund, payout) over gRPC and REST.

Both run on a double-entry wallet ledger in Postgres. Writes are idempotent and
history is append-only. Events go to Kafka through a transactional outbox, as
Protobuf registered in a schema registry.

## Docs

| Doc | What's in it |
|---|---|
| [docs/design.md](docs/design.md) | ledger model, invariants and where each is enforced, write path, outbox ordering, charge state machine, decisions and trade-offs |
| [docs/benchmarks.md](docs/benchmarks.md) | 50M-entry query tuning (EXPLAIN before/after), k6 load tests for quotes and trips |
| [docs/chaos.md](docs/chaos.md) | fault injection (SIGKILL, DB freeze, failover, Kafka kill) and the five bugs it found |
| [docs/reconciliation.md](docs/reconciliation.md) | nightly matching against a simulated processor file, drift, auto-filed issues |

## Headline numbers

One laptop (Ryzen 9 7845HX, 16 GB, Docker Desktop on WSL2), with k6 on the
same machine.

- **Queries at 50M entries.** The `platform_revenue` balance dropped from 1,272 ms to 0.02 ms, using a covering index and balance checkpoints. One day's totals dropped from 859 ms to 51 ms (BRIN). Monthly partitioning was measured and rejected.
- **Trips** (quote → authorize → capture).
  - With one revenue account: saturated at ~170/s, because of a hot row lock.
  - With 16 shards: 800/s at p99 ~21 ms. The ceiling is ~1,390/s; it has not been profiled.
- **Quotes** at 1000/s: p50/p99 were 0.87/2.86 ms with the in-process rule cache and 1.00/4.07 ms without it. From 2000/s up, p99 is 17–30 ms. The time is spent outside the handler, and this is still open.
- **Chaos.** 24 retrying clients ran trips while faults were injected.
  - With sync replication and a durable broker, every run passed every invariant: no double charges, no lost acknowledgements, books balanced.
  - Async replication lost 1,431 acknowledged operations in one failover.
- **Reconciliation.** Six nights on the 50M database. All 311 injected breaks were found, with no false positives, at ~3 s per night.

## Run it

Needs Docker only. Go runs in a container; with a local Go 1.26+, prefix
commands with `GO=go`. Generated output (benchmarks, load tests, chaos,
reconciliation) goes to `out/`, which is gitignored.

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

The commands below show idempotency: sending the same request again returns
200 with `Idempotent-Replayed: true`, and the balance stays at 1500.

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

## How correctness is tested

The tests run against real Postgres and Redpanda, with the race detector. The
key ones:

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

**Mutation checks.** For ten of the safety mechanisms, I removed the mechanism
on purpose and saw a test fail, then put it back. The mechanisms include:

- the account row lock;
- shard locks in the relay;
- projector dedup;
- the charge row lock;
- the checkpoint boundary;
- the migration lock.

For example, without the account lock, 52–54 of the 100 spends succeed
instead of 33.

## Use of AI tools

Claude Code wrote the first versions of every milestone. They were verified in
these ways:

- by the integration tests and mutation checks above;
- by manual runs against the live services;
- for benchmarks, by numbers taken from the tools' own output and checked against plan changes;
- for chaos, by a failing run before each fix and a re-run after it;
- for reconciliation, against the simulator's answer key.

Two AI-proposed explanations were tested and rejected:

- request logging as the cause of the quote p99 tail;
- a first checkpoint design whose correctness argument was wrong.

A harness bug, where the chaos script restarted the killed primary, was caught
by checking which node the verifier read. It was not taken as proof that
"sync replication loses data".
