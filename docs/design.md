# Fare + wallet ledger: design

Status: M1 (ledger core), M2 (outbox relay → Kafka), M3 (fare service + payments), M4 (scale + tuning), M5 (chaos) and M6 (reconciliation) built. Measured numbers are in [benchmarks.md](benchmarks.md), [chaos.md](chaos.md) and [reconciliation.md](reconciliation.md).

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
  is the source of truth. Since M4 the sum is split as a checkpoint plus the
  entries after it (see [Balance checkpoints](#balance-checkpoints)); the
  checkpoint is a derived cache that can be dropped and rebuilt.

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
| Protected accounts never go negative | balance check under `SELECT … FOR NO KEY UPDATE` | (application only, see below) |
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
2. **Lock accounts** with `SELECT … WHERE id = ANY($1) ORDER BY id FOR NO KEY UPDATE`.
   The fixed order means two transfers over the same accounts can't deadlock.
   (`FOR UPDATE` until M4. The weaker mode still excludes other writers, but
   it doesn't block the `KEY SHARE` lock that foreign keys to `accounts`
   take, such as a checkpoint upsert.)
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
  against $10.00 and checks that exactly 33 succeed. With the lock removed,
  the test fails (52–54 succeed). That run checks the test can actually catch
  the bug.
- **Process killed mid-transfer.** Nothing is visible until COMMIT, so a crash
  rolls everything back. The client retries with the same key and either gets
  the committed result or a fresh attempt. M5 tested this with SIGKILLs
  of the services and of Postgres mid-traffic ([chaos.md](chaos.md)).

### Decisions and trade-offs

- **Failed requests don't consume their key.** A rejected transfer (e.g.
  insufficient funds) rolls back, so a retry is evaluated again. That is right
  for a wallet that gets topped up between attempts. The cost: two retries of
  one key can get different answers (fail, then succeed). The alternative,
  Stripe-style, stores the error response under the key. Revisit if a caller
  needs stable failures.
- **Derived balances cost a `SUM` per check.** At 50M entries this took
  1.27 s for `platform_revenue`. M4 fixed it with a covering index and
  checkpoints (now 0.02 ms) and measured monthly partitions without adopting
  them; see [M4](#scale-and-tuning-m4). A mutable `balance` column would have
  been simpler, but it breaks the "never updated in place" rule and adds a
  write hotspot per wallet.
- **Pessimistic locking over SERIALIZABLE.** A row lock costs one lock per
  account and never needs retries. SERIALIZABLE would need a retry loop for
  every write. The cost is hot accounts: M4's load test found the single
  `platform_revenue` row capping trips at ~170/s, and fixed it with 16 shards
  per platform account (see [M4](#scale-and-tuning-m4)).
- **Outbox event per entry, keyed by account ID.** Kafka keeps per-account
  ordering, which is what consumers of a balance feed need. A transaction-level
  event can be added beside it if a consumer needs the whole transfer at once.

## Event publishing (M2)

```
ledger.Post ──(same DB tx)──▶ outbox ──relay workers──▶ Kafka ledger.entry_posted ──▶ balance-projector ──▶ balance_projection
                                          (shard locks)    key = account_id                 (dedup by entry_id)
                                                           Protobuf, schema registry
```

### Delivery guarantee: at-least-once on the wire, exactly-once in effect

The relay marks a row published only after Kafka acknowledged it. If it dies
between the ack and the DB commit, the row is still pending and is sent again.
No setting removes that window. Kafka's idempotent producer only dedups
retries within one producer session. Kafka transactions can't commit
atomically with a Postgres transaction.

So the guarantee is split:

- **Relay:** at-least-once, never loses an event (the row stays until acked).
- **Consumers:** idempotent. Each entry has a unique `entry_id`. The projector
  inserts it into `projector_applied_entries` and applies the amount in the
  same DB transaction, only if that insert was new. Since M5 it does this for
  a whole poll per transaction; one commit per entry couldn't keep up once
  commits waited for a synchronous standby. Kafka offsets are
  committed after the DB commit, so a crash there replays records, and the
  dedup table absorbs them.

`TestCrashAfterProduceIsAbsorbedByProjector` injects the crash
(`Config.AfterProduce` returns an error after the ack). The topic ends up with
every event twice, and the projection still equals the ledger. With the dedup
check removed, that test fails: balances come out doubled.

### Ordering: shard locks, not row-level SKIP LOCKED

Consumers of an account's feed need its events in order. Kafka gives order per
partition, and the record key (account ID) maps an account to one partition.
The relay must also *send* them in order.

The usual multi-worker outbox pattern, `SELECT … FOR UPDATE SKIP LOCKED LIMIT n`,
breaks this. Worker A takes rows 1–25 and worker B takes 26–50. Both can hold
events for the same account, and B can finish first. That failure was measured,
not assumed: with the relay switched to row-level SKIP LOCKED,
`TestRelayPreservesPerAccountOrder` fails (e.g. "entry 4931 after 5226").

Instead, each outbox row has a stored `shard` = hash(partition key) mod 16
(migration 0002). A worker publishes a shard only inside a transaction holding
`pg_try_advisory_xact_lock(class, shard)`. It takes the oldest pending rows
of that shard, produces them, marks them, and commits. Then the next worker can
take the shard. So:

- one account → one shard → one publisher at a time → outbox order;
- 16 shards spread across any number of workers. A worker that can't get a
  shard's lock skips it (the shard-level equivalent of SKIP LOCKED).

Per-account order of outbox IDs matches commit order, because `Post` locks the
account rows. Two transactions touching one account insert their outbox rows
one after the other.

### Trade-offs

- **A DB transaction stays open across the Kafka produce** (milliseconds
  locally). It holds only the shard's advisory lock, not ledger rows, so
  `Post` is never blocked by the relay. Shard count caps relay parallelism at
  16. Raising it means a migration, since the modulus is in the generated
  column.
- **A bad row blocks its shard.** If a row can't be encoded, the relay errors
  on that shard every pass instead of skipping the row. Skipping would make
  every consumer's view of that account silently wrong. A blocked shard shows
  up as growing outbox lag (logged every 10 s now; a Prometheus alert in
  Project 3).
- **Published rows are kept** (`published_at` set) for audit and debugging. A
  retention job that deletes rows older than N days is still to do.
- **Polling, not LISTEN/NOTIFY.** An idle relay polls every 100 ms. A NOTIFY
  from `Post` would cut idle latency and load; it's an easy follow-up.
- **The projector is a read model, not a second ledger.** It lives in the same
  Postgres for convenience; in production it would be the consuming service's
  own store. It can be rebuilt from Kafka by truncating both projector tables
  and resetting the consumer group. That works because the topic is the full
  history. A dedup-only projector with a short topic retention couldn't do it.
  The dedup table grows by one row per entry; a watermark per partition can
  replace it at M4 scale.
- **"Never loses an event" assumes a durable broker.** M5 showed Redpanda's
  dev-mode write caching acknowledging records it then lost on SIGKILL. The
  relay had marked those rows published, so they were gone from Kafka for
  good. The projector now logs `ErrDataLoss` and keeps consuming instead of
  crash-looping, and `outbox-relay republish -since <window>` re-sends from
  the outbox; dedup absorbs the rest. See [chaos.md](chaos.md#3-redpanda-in-dev-mode-loses-acknowledged-records).
- **`entry_id` is unique only while no commit is ever lost.** After an
  asynchronous failover the new primary re-issued IDs of lost entries that
  had already been published, and the projector dropped the new entries as
  duplicates. That is one more reason replication is synchronous.

### Schema

`proto/ledger/v1/events.proto` is the contract. The `.proto` text is embedded
in the binaries and registered under `<topic>-value` (TopicNameStrategy) at
startup. Every message carries the Confluent wire header (magic byte, schema
ID, message index), so any Confluent-compatible consumer can decode it. With
the subject at BACKWARD compatibility, the registry rejects retyping a field
(`int64 amount` → `string`) and accepts adding one. That is checked by
`TestSchemaRegistryRejectsBreakingChange`. Times are `int64` Unix micros rather
than `google.protobuf.Timestamp`, so the registered schema has no imports to
resolve.

## Fare service and payments (M3)

`fared` serves two gRPC services, `FareService` and `PaymentsService`
([proto/fare/v1/fare.proto](../proto/fare/v1/fare.proto)). The same API is
available as REST/JSON through grpc-gateway, which proxies through the real
gRPC server, so both share one error mapping and one interceptor chain.

### Pricing

```
fare     = max(round(metered × surge) + booking_fee, minimum_fare)
metered  = base + round(per_km × km) + round(per_minute × min)
discount = min(floor(fare × promo%), promo_max)        total = fare − discount
```

Worked example (rule: base 250, 120/km, 30/min, fee 200, min 700): 5.25 km and
15 min at 1.5× surge. Metered is 250 + 630 + 450 = 1330. Surged that is 1995,
so surge adds 665. Plus the fee, the fare is 2195. A 20% promo capped at 300
takes off 300, for a total of 1895. All money is integer cents. Each division
rounds half up at one fixed point, so a quote is reproducible to the cent.
`TestComputeProperties` checks that the breakdown always sums to the fare, the
fare never goes below the minimum, more distance, time or surge never lowers
the fare, and the rider always pays at least 1.

- **Versioned rules.** `pricing_rules` is append-only (trigger), keyed by
  `(region, version)`. Publishing creates the next version, and concurrent
  publishes get distinct versions. A version can carry a future
  `effective_from`; it is loaded early and switches on by itself.
  Every charge stores the `rule_version` that priced it.
- **In-process rule cache.** Quoting never touches Postgres. The cache is an
  immutable snapshot swapped atomically, so readers take no locks. A trigger
  on `pricing_rules`/`promos` sends `NOTIFY pricing_changed`, and each fared
  instance reloads on it. Measured publish → visible: 2–7 ms in tests (median about 3 ms), and
  under 200 ms by hand against the running server. Notifications sent while
  disconnected are lost, so the cache also reloads on reconnect and every
  minute.
- **Redis holds short-lived state.**
  - `surge:<region>`, in basis points. The demand pipeline (Project 2) writes
    it with a TTL, so a stalled writer decays to 1.0×. Clamped to the rule's
    max. If Redis is down, quotes fail open at 1.0×: revenue is lost, but
    rides aren't. That's a deliberate choice, and it's logged.
  - `quote:<id>`, a locked price with a 2-minute TTL. Losing one only means
    re-quoting. A quote that can't be stored is an error, because the rider
    couldn't book it.

### Charge state machine

```
            authorize                capture                 refund (0..n, ≤ paid)
  (quote) ───────────▶ AUTHORIZED ─────────────▶ CAPTURED ─────────┐
                            │                        ▲             │
                            │ void                   └─────────────┘
                            ▼
                         VOIDED
```

| Transition | Ledger legs (sum to 0) |
|---|---|
| authorize A | wallet −A, hold +A |
| capture (fare F, rider pays P = F − d, commission c) | hold −A, wallet +(A−P), driver +(F−c), revenue +c, promo_expense −d |
| void | hold −A, wallet +A |
| refund R | platform_revenue −R, wallet +R |
| payout X | driver_payable −X, processor_clearing +X |

Each transition is one Postgres transaction. It locks the charge row, checks
the transition is legal, posts the ledger transfer with `ledger.PostTx` (Post
inside the caller's transaction, added in M3), and updates the charge. Charge
state and money therefore can't disagree. Mutation check: with authorize's
ledger post moved after the charge commit, `TestInsufficientFundsIsAtomic`
fails. A charge is left behind for a hold that never happened.

- **Each rider has their own hold account** (`wallet_holds`), not one shared
  account. The ledger locks every account a transfer touches, so a shared hold
  account would serialise every authorization on the platform.
- **Idempotency.**
  - Authorize and Refund take client keys (stored with a request hash; same
    key + different body → 409).
  - Capture and Void are idempotent by state: repeating an identical capture
    returns the charge, and a different capture is refused.
  - Ledger keys are derived from the charge (`charge:<id>:capture`), so even a
    replayed transition can't move money twice.
  - `charges.quote_id` is UNIQUE: one charge per quote, whatever keys a client
    invents.
- **Promos:** one redemption per rider per promo (`promo_redemptions` PK).
  The row is written in the authorize transaction and deleted on void.
- **Capture rules.** The final fare may differ from the quote (shorter trip).
  The discount shrinks if needed so the rider still pays ≥ 1. If the rider's
  share exceeds the hold, capture is refused. There is no automatic re-auth.
- **Layers of protection.** The charge row lock serialises transitions.
  Without it, the database CHECK `refunded_amount ≤ captured_amount` stops
  over-refunds (mutation-tested). A hold account also can't go negative, so a
  racing capture and void can't both take the money.
- **Pool safety.** Transition code uses only its transaction's connection.
  Account lookups happen before the transaction opens. Otherwise every pooled
  connection could be held by a transaction waiting for a second one. Tests
  run with `MaxConns = 8` and dozens of goroutines to keep this honest.

### Error contract

gRPC codes carry a `google.rpc.ErrorInfo` reason. The gateway maps codes to
HTTP and includes the reason in the body.

| Reason | gRPC | HTTP |
|---|---|---|
| `INVALID_REQUEST`, `CURRENCY_MISMATCH`, `PROMO_INVALID` | InvalidArgument | 400 |
| `INSUFFICIENT_FUNDS`, `INVALID_CHARGE_STATE`, `PROMO_ALREADY_REDEEMED`, `CAPTURE_EXCEEDS_AUTHORIZATION`, `REFUND_EXCEEDS_CAPTURE` | FailedPrecondition | 400 |
| `ACCOUNT_NOT_FOUND`, `CHARGE_NOT_FOUND`, `NO_PRICING_RULE`, `QUOTE_NOT_FOUND` | NotFound | 404 |
| `IDEMPOTENCY_KEY_REUSED`, `QUOTE_ALREADY_CHARGED` | AlreadyExists | 409 |

### Known gaps

- **No authentication.** Nothing checks that a wallet belongs to the
  `rider_id` in the request.
- **Ledger key namespaces.** Raw `/v1/transfers` keys share a namespace with
  derived keys (`charge:…`, `refund:…`, `payout:…`). A raw transfer that
  happened to use one would make the later transition fail with a conflict. It
  could never double-charge.
- **Refunds go to the wallet** (store credit) and are funded by platform
  revenue. Card refunds and clawing back the driver's share are policy
  questions for later.
- **Hot accounts.** Fixed in M4: every system account (`platform_revenue`,
  `promo_expense`, `processor_clearing`) is sharded 16 ways.

## Scale and tuning (M4)

Full method and numbers: [benchmarks.md](benchmarks.md). This section records
the decisions and the correctness arguments behind them.

### What changed

| Change | Why | Result at 50M entries |
|---|---|---|
| `entries (account_id, id) INCLUDE (amount)` replaces `entries (account_id)` | index-only balance tails and "recent activity" in entry order | recent activity 37 → 0.03 ms |
| `balance_checkpoints` + `ledger-maint` | a balance no longer sums an account's whole history | `platform_revenue` balance 1,272 → 0.02 ms |
| BRIN on `entries.created_at`, `transactions.created_at` | time-range scans (reconciliation) without a B-tree on every write | daily totals 859 → 51 ms |
| `jit=off` | JIT added ~4 ms to a 0.02 ms query | |
| account lock `FOR NO KEY UPDATE` | see below | |
| 16 shards per platform account | the single revenue row capped trips at ~170/s | 800 trips/s at p99 ~21 ms |
| monthly partitioning | measured, **not adopted**: slower for every query except monthly statements | |

Accepted regression: a driver's monthly statement went from 0.04 to 0.97 ms
(the planner now combines the covering index with BRIN). It is not on a hot
path.

### Balance checkpoints

`balance_checkpoints(account_id, last_entry_id, balance)` holds the sum of an
account's entries with `id ≤ last_entry_id`. A balance read is that sum plus
the entries after it. An account without a checkpoint just sums everything,
so checkpoints are optional and can be dropped at any time.

The risk is a checkpoint that skips an entry. IDs are assigned at INSERT, not
COMMIT. If entry 100 could commit after entry 105 of the same account, a
checkpoint taken in between would set `last_entry_id = 105`. Entry 100 would
then be neither in the checkpoint nor in any later tail. It can't happen here
because two facts hold together:

1. `Post` locks every account it writes until commit, so writes to one account
   run one after another.
2. `entries.id` is an identity sequence with `CACHE 1`, so IDs follow real time
   across sessions. With a larger cache each session pre-allocates a block, and
   a later insert could get a lower ID.

So within one account, ID order is commit order. The refresh therefore takes
no lock and never touches the hot path. `TestEntriesSequenceIsUncached` fails
if someone adds a sequence cache. `TestCheckpointDuringInFlightTransfer` holds
a transfer open, refreshes, commits, and checks that nothing was lost. The
upsert only moves `last_entry_id` forward, so concurrent refreshes are
harmless.

`ledger-maint` scans entries added since its last pass and refreshes accounts
with ≥ `CHECKPOINT_MIN_NEW_ENTRIES` (default 500) new ones. Riders with a
handful of entries never get a checkpoint, and they don't need one.

### `FOR NO KEY UPDATE`

The checkpoint upsert has a foreign key to `accounts`, so it takes a
`KEY SHARE` lock on the account row. `FOR UPDATE` conflicts with that, so a
refresh would queue behind every in-flight transfer on a hot account. The test
above deadlocked with `FOR UPDATE`. `FOR NO KEY UPDATE` still excludes other
writers, which is all the balance check needs, because account keys never
change.

### Hot accounts: sharding

Under load, every capture locked the one `platform_revenue` row and held it
through its commit's WAL flush. That allowed one capture per flush, and the
load test flattened at ~170 trips/s with 18 sessions queued on that tuple.
Every system account (revenue, promo expense, processor clearing) is now 16 accounts
(`platform_revenue:USD:00`–`:15`), chosen by `fnv32a(charge_id) mod 16`:

- a refund reverses revenue on the shard its capture credited;
- payouts shard `processor_clearing` the same way, by payout key;
- `Service.PlatformBalance` sums the shards. The pre-M4 unsharded account (if
  present) is included, so no history is lost;
- the shard count can grow, but not shrink: old shards keep their balances
  and are still summed.

Each shard is still checkpointed, so a revenue balance is 16 index probes
rather than one. That is a fair trade for lifting write throughput from ~170
trips/s past 800.

### Online migrations

`CREATE INDEX CONCURRENTLY` can't run inside a transaction. A migration whose
first line is `-- migrate:no-transaction` is run one statement at a time,
outside a transaction, and is recorded only after every statement succeeds.
Each statement is written to be safe to re-run (`IF NOT EXISTS`/`IF EXISTS`),
so a crash partway through can simply be retried. A failed concurrent build
leaves an `INVALID` index behind, which `IF NOT EXISTS` would then skip. So a
no-transaction migration refuses to run, or to record itself, while any
invalid index exists, and the operator drops it (manual today).

Migrators wait for the lock by polling `pg_try_advisory_lock`, not by
blocking in `pg_advisory_lock`. A blocked statement holds a snapshot, and a
concurrent index build waits for older snapshots, so replicas starting
together on a fresh database deadlocked (found in M5;
`TestConcurrentMigratorsOnEmptyDatabase`).

## Failure behaviour (M5)

Method, every run and the evidence: [chaos.md](chaos.md). The decisions:

- **Synchronous replication.** With asynchronous replication and a standby
  3 s behind, a failover lost 1,431 acknowledged operations; with synchronous
  replication it lost none. Production should run two standbys with
  `synchronous_standby_names = 'ANY 1 (s1, s2)'`, so one standby can be down
  without stopping writes.
- **Fence the old primary.** `target_session_attrs=read-write` finds the new
  primary, but it would just as happily use an old primary that comes back.
  A failover manager (Patroni with a leader lock) must make sure the old one
  only ever rejoins as a standby (`pg_rewind`).
- **Durable broker for the ledger topic:** RF 3, `acks=all`,
  `min.insync.replicas=2`, no write caching. The outbox can repair a broker
  that loses data (`outbox-relay republish`), but only after an operator
  notices the projector's data-loss alert.
- **Clients must retry with the same key and the same body.** The harness
  client does, and across 2,205 retried calls in the passing fault runs
  nothing was applied twice.
  Capture and void need no key: they are idempotent by charge state.

What held under every fault, the async runs included: no double charges,
books balanced, holds equal to open charges, drivers paid exactly. Each of
these invariants is enforced inside one Postgres transaction, so losing a
suffix of history leaves an older but consistent ledger.

## Reconciliation (M6)

Details and evidence: [reconciliation.md](reconciliation.md). The decisions:

- **Reconcile the clearing account, not wallets.** The processor only sees
  money crossing the platform boundary: top-ups and payouts. Those are
  exactly the entries on `processor_clearing`. Everything else is internal
  and covered by the ledger's own invariants, which the same run re-checks.
- **The idempotency key is the shared reference.** It already identifies a
  request uniquely and is sent to the processor as the merchant reference,
  so matching needs no extra mapping table.
- **Breaks are state, not a daily diff.** Items stay open across runs until
  matched. A day-late settlement waits within a grace period and then
  resolves itself, and a real discrepancy is reported every day (stale after
  7) until a correcting entry closes it. The ledger is never edited to make
  the two sides agree.
- **An independent load check.** Drift is explained by unmatched items by
  construction, so it can't catch a loading bug. The load gap (ledger total
  from `entries` minus loaded items) can.
- **A simulator with an answer key, not hand-made fixtures.** Tests require
  the job to find exactly the injected discrepancies, at random rates, and
  on the 50M-entry database.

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
| M2 | Outbox relay → Kafka (Redpanda locally), Protobuf + schema registry, shard-locked relay workers (per-account order), projector consumer with dedup by `entry_id` | **done** |
| M3 | Fare service: versioned pricing rules in Postgres, in-process rule cache refreshed via LISTEN/NOTIFY, Redis for surge and quotes; gRPC + REST gateway; authorize → capture / void → refund, and payouts, on top of the ledger | **done** |
| M4 | Scale + tuning: seed 50M+ entries, `EXPLAIN ANALYZE` before/after (covering index, monthly partitions, checkpoints); k6/ghz p50/p99 at target QPS with and without cache | **done** |
| M5 | Chaos: kill pods mid-transfer, duplicate Kafka deliveries, Postgres failover; assert zero double charges | **done** |
| M6 | Nightly reconciliation against a simulated processor feed; drift report + auto-filed issue | **done** |
