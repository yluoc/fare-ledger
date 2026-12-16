# fare-wallet-ledger

A double-entry wallet ledger in Go and Postgres, the base of a ride-hailing
fare and payments service. Writes are idempotent, history is append-only, and
events go to Kafka through a transactional outbox, as Protobuf registered in a
schema registry.

Design, invariants and trade-offs are in [docs/design.md](docs/design.md).

## Run it

Needs Docker only. Go runs in a container; if you install Go 1.26+, prefix
commands with `GO=go`.

```sh
make test       # starts Postgres (:55432) and Redpanda (Kafka :29092, schema registry :28081), runs all tests with -race
make run        # API on http://localhost:8080
make relay      # publishes the outbox to Kafka topic ledger.entry_posted
make projector  # consumes it into the balance_projection table
```

```sh
W=$(curl -s -XPOST localhost:8080/v1/accounts -d '{"kind":"rider_wallet","currency":"USD"}' | jq -r .id)
C=$(curl -s -XPOST localhost:8080/v1/accounts -d '{"kind":"processor_clearing","currency":"USD","allow_negative":true}' | jq -r .id)
curl -i -XPOST localhost:8080/v1/transfers -H 'Idempotency-Key: topup-1' \
  -d '{"kind":"topup","currency":"USD","legs":[{"account_id":"'$W'","amount":1500},{"account_id":"'$C'","amount":-1500}]}'
# Send it again: 200 with Idempotent-Replayed: true, and the balance is still 1500.
curl -s localhost:8080/v1/accounts/$W/balance
```

## Layout

```
cmd/ledgerd/            HTTP server, graceful shutdown
cmd/outbox-relay/       outbox → Kafka publisher (N workers)
cmd/balance-projector/  Kafka consumer → balance read model
proto/ledger/v1/        event schema (source of truth; `make proto` regenerates gen/)
gen/                    generated Go code (committed)
internal/db/            embedded SQL migrations + advisory-locked runner
internal/ledger/        posting, idempotency, locking, balances (+ tests)
internal/events/        Protobuf + schema-registry codec, outbox payload mapping
internal/outbox/        shard-locked relay (+ Kafka integration tests)
internal/projector/     idempotent consumer
internal/httpapi/       JSON handlers and error → status mapping
```

## What the tests prove

| Test | Claim |
|---|---|
| `TestConcurrentDuplicateDeliveries` | 50 simultaneous copies of one request → exactly 1 write, all callers get the same ID |
| `TestConcurrentSpendsNeverOverdraw` | 100 concurrent $0.30 spends on $10.00 → exactly 33 succeed, balance $0.10 |
| `TestKeyReuseWithDifferentBodyIsRejected` | a reused key with a changed body → 409, nothing written |
| `TestDatabaseGuards` | Postgres itself rejects unbalanced commits and any UPDATE/DELETE of entries |
| `TestLedgerMatchesModel` | property test (rapid): random transfers and retries match an in-memory model; balances sum to 0; no protected account goes negative |
| `TestRelayPreservesPerAccountOrder` | 4 relay workers, ~450 entries: every entry published once, each account on one partition, entry IDs strictly increasing per account |
| `TestCrashAfterProduceIsAbsorbedByProjector` | relay crashes after Kafka ack, before marking → every event lands twice; projector still matches the ledger exactly |
| `TestSchemaRegistryRejectsBreakingChange` | registry rejects retyping a field, accepts adding one |

Mutation checks (each change made on purpose, test seen failing, change reverted):

| Change | Test that catches it |
|---|---|
| drop `FOR UPDATE` from the account lock | overdraw test: 52–54 of 100 spends succeed instead of 33 |
| relay uses row-level `FOR UPDATE SKIP LOCKED` instead of shard locks | order test: "entry 4931 after 5226" |
| projector skips its dedup check | crash test: projection −6668 vs ledger −3334 |

## Numbers

Filled in at M4 (50M-row `EXPLAIN ANALYZE` before/after, p50/p99 at target QPS).

## Use of AI tools

Claude Code wrote the first versions of M1 and M2. They were verified by the
integration tests above, run against real Postgres and Redpanda with the race
detector, by the mutation checks, and by manual runs (curl against the API;
relay and projector binaries against a live outbox).
