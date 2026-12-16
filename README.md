# fare-wallet-ledger

A double-entry wallet ledger in Go and Postgres, the base of a ride-hailing
fare and payments service. Writes are idempotent, history is append-only, and
events are published through a transactional outbox.

Design, invariants and trade-offs are in [docs/design.md](docs/design.md).

## Run it

Needs Docker only. Go runs in a container; if you install Go 1.25+, prefix
commands with `GO=go`.

```sh
make test   # starts Postgres on :55432, runs all tests with -race
make run    # API on http://localhost:8080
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
internal/db/            embedded SQL migrations + advisory-locked runner
internal/ledger/        posting, idempotency, locking, balances (+ tests)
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

Mutation check: with `FOR UPDATE` removed from the lock query, the overdraw
test fails (52–54 of 100 spends succeed instead of 33).

## Numbers

Filled in at M4 (50M-row `EXPLAIN ANALYZE` before/after, p50/p99 at target QPS).

## Use of AI tools

Claude Code wrote the first version of M1. It was verified by the integration
tests above, run against a real Postgres with the race detector, by the
mutation check, and by a manual curl run of the API.
