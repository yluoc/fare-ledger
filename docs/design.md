# Fare + wallet ledger: design

Status: M1 (ledger core) built. Later milestones are planned; they are listed at the end.

## Goal

A ride-hailing payments backend: a fare service that prices trips, and a wallet
ledger that moves money between riders, drivers and the platform. The ledger
must be correct even when clients retry, requests arrive twice, or a process
dies mid-write. "Correct" here means the invariants below hold.

## Ledger model

- **Accounts** have a kind (`rider_wallet`, `driver_payable`, `platform_revenue`,
  `promo_expense`, `processor_clearing`) and a single currency. Only accounts
  with `allow_negative` (normally `processor_clearing`, which stands for money
  owed by or to the outside world) can go below zero.
- **Transactions** group two or more **entries**. An entry is a signed amount in
  minor units (cents): positive increases the account's balance, negative
  decreases it. This is double-entry bookkeeping with signs instead of
  debit/credit columns. The two are equivalent, and signs make "sums to zero"
  one `SUM`.
- **Balances** are `SUM(amount)` over an account's entries. No stored balance
  is ever updated.

Example: a rider tops up $15, then takes a $12 trip with a $2 promo.

| transaction | account            | amount |
|-------------|--------------------|-------:|
| topup       | rider_wallet       |  +1500 |
| topup       | processor_clearing |  -1500 |
| fare        | rider_wallet       |  -1000 |
| fare        | promo_expense      |   -200 |
| fare        | driver_payable     |   +900 |
| fare        | platform_revenue   |   +300 |

## Invariants and where each is enforced

| Invariant | Application | Database |
|---|---|---|
| Each transaction sums to 0 per currency | `Validate()` | deferred constraint trigger `entries_balanced`, checked at COMMIT |
| History is append-only | no update paths exist | `BEFORE UPDATE OR DELETE` triggers raise |
| Entry currency = account currency | checked after the row lock | composite FK `(account_id, currency)` → `accounts(id, currency)` |
| A key takes effect at most once | `INSERT … ON CONFLICT DO NOTHING` | `UNIQUE (idempotency_key)` |
| Protected accounts never go negative | balance check under `SELECT … FOR UPDATE` | (application only, see below) |
| Every entry gets an event | entries and outbox in one statement | same DB transaction |

Each invariant has two layers where it can. The DB layer catches bugs in
application code. `TestDatabaseGuards` bypasses the application and checks that
Postgres still refuses an unbalanced commit, an `UPDATE` and a `DELETE`.

## Write path (`Ledger.Post`)

One DB transaction, READ COMMITTED:

1. **Claim the key:** `INSERT INTO transactions … ON CONFLICT (idempotency_key) DO NOTHING RETURNING id`.
   If no row comes back, the key already exists: roll back and *replay*. Replay
   compares the stored SHA-256 of the request body. If it matches, return the
   original transaction with `Replayed = true`. If not, return
   `ErrIdempotencyConflict` (HTTP 409).
2. **Lock accounts** with `SELECT … WHERE id = ANY($1) ORDER BY id FOR UPDATE`.
   The fixed order means two transfers over the same accounts can't deadlock.
3. **Check** that every account exists, its currency matches, and each payer
   without `allow_negative` stays ≥ 0. The balance is read under the lock.
4. **Write** the entries and their outbox rows in one CTE statement.
5. **Commit.** The deferred balance trigger fires here.

### Concurrency cases

- **Same key, at the same time.** The second `INSERT` blocks on the unique
  index until the first transaction ends. If the first commits, the second gets
  no row and replays. If it rolls back (e.g. insufficient funds), the second
  proceeds as a new request. `TestConcurrentDuplicateDeliveries` sends 50
  copies at once and checks that exactly one write happens.
- **Different keys spending from one wallet.** The row lock serialises the
  balance checks. `TestConcurrentSpendsNeverOverdraw` sends 100 × $0.30 spends
  against $10.00 and checks that exactly 33 succeed. With `FOR UPDATE` removed,
  the test fails (52–54 succeed). That run checks the test can actually catch
  the bug.
- **Process killed mid-transfer.** Nothing is visible until COMMIT, so a crash
  rolls everything back. The client retries with the same key and either gets
  the committed result or a fresh attempt. M5 tests this with real pod kills.

### Decisions and trade-offs

- **Failed requests don't consume their key.** A rejected transfer (e.g.
  insufficient funds) rolls back, so a retry is evaluated again. That is right
  for a wallet that gets topped up between attempts. The cost: two retries of
  one key can get different answers (fail, then succeed). The alternative,
  Stripe-style, stores the error response under the key. Revisit if a caller
  needs stable failures.
- **Derived balances cost a `SUM` per check.** This is fine at test scale, and
  it gets slow as an account's history grows. M4 measures that before fixing
  it. The options are a covering index `(account_id) INCLUDE (amount)`, monthly
  partitions, and an append-only `balance_checkpoints` table (sum up to entry N,
  plus the tail). A mutable `balance` column is the simplest fix, but it breaks
  the "never updated in place" rule and adds a write hotspot per wallet.
- **Pessimistic locking over SERIALIZABLE.** `FOR UPDATE` costs one lock per
  account and never needs retries. SERIALIZABLE would need a retry loop for
  every write. Hot accounts (`platform_revenue`) are a contention risk; M4
  load-tests this. If it shows up, the fix is sub-accounts (sharded revenue
  accounts summed on read).
- **Outbox event per entry, keyed by account ID.** Kafka keeps per-account
  ordering, which is what consumers of a balance feed need. A transaction-level
  event can be added beside it if a consumer needs the whole transfer at once.

## API (M1: JSON over HTTP)

| Method | Path | Notes |
|---|---|---|
| POST | `/v1/accounts` | `{kind, currency, allow_negative}` → 201 |
| GET | `/v1/accounts/{id}` | |
| GET | `/v1/accounts/{id}/balance` | |
| POST | `/v1/transfers` | `Idempotency-Key` header required. 201 = new, 200 + `Idempotent-Replayed: true` = replay |

Errors: 400 invalid / currency mismatch, 404 unknown account, 409 key reused
with a different body, 422 insufficient funds.

## Milestones

| | Scope | Status |
|---|---|---|
| M1 | Ledger core: schema, idempotent posting, outbox table, HTTP API, correctness + property tests | **done** |
| M2 | Outbox relay → Kafka (Redpanda locally), Protobuf + schema registry, `FOR UPDATE SKIP LOCKED` relay workers, consumer dedup by `entry_id` | |
| M3 | Fare service: versioned pricing rules in Postgres, in-process rule cache refreshed via LISTEN/NOTIFY, Redis for promo/rider state; gRPC + REST gateway; charge → capture → refund / payout state machine on top of the ledger | |
| M4 | Scale + tuning: seed 50M+ entries, `EXPLAIN ANALYZE` before/after (covering index, monthly partitions, checkpoints); k6/ghz p50/p99 at target QPS with and without cache | |
| M5 | Chaos: kill pods mid-transfer, duplicate Kafka deliveries, Postgres failover; assert zero double charges | |
| M6 | Nightly reconciliation against a simulated processor feed; drift report + auto-filed issue | |
