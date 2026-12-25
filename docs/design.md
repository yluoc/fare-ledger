# Fare + wallet ledger: design

This document explains how the system is built. It lists the invariants
(rules that must always be true) and the reasons behind each decision.

Other documents:

- Measurements: [benchmarks.md](benchmarks.md).
- Fault-injection results (tests where we break things on purpose):
  [chaos.md](chaos.md).
- Reconciliation (checking our records against the payment processor's
  records): [reconciliation.md](reconciliation.md).

M1–M6 are the build milestones (the steps in which the project was built):

- M1: ledger core
- M2: outbox → Kafka
- M3: fare service + payments
- M4: scale and tuning
- M5: chaos
- M6: reconciliation

## Goal

This is the payments backend for a ride-hailing app. It has two parts:

- A **fare service**. It calculates the price of a trip.
- A **wallet ledger**. It moves money between riders, drivers and the platform.

The ledger must stay correct in hard cases:

- a client retries a request;
- the same request arrives twice;
- a process dies in the middle of a write.

"Correct" here means that the invariants below are always true.

## Ledger model

- **Accounts.** Each account has a kind and one currency. The kinds are
  `rider_wallet`, `driver_payable`, `platform_revenue`, `promo_expense` and
  `processor_clearing`.
  - Only accounts with `allow_negative` can go below zero.
  - Normally this is only `processor_clearing`. This account stands for money
    that the outside world owes us, or that we owe the outside world.
- **Transactions.** A transaction is a group of two or more **entries**.
  - An entry is an amount with a sign (+ or −). The amount is in minor units
    (cents).
  - A positive amount increases the account's balance. A negative amount
    decreases it.
  - This is double-entry bookkeeping (every money movement is written on at
    least two accounts, and the parts add up to zero).
  - Classic bookkeeping uses separate debit and credit columns. We use + and −
    signs instead. The two ways mean the same thing. With signs, checking
    "the parts add up to zero" is just one `SUM`.
- **Balances.** A balance is `SUM(amount)` over all entries of an account.
  - We do not store a balance as the source of truth.
  - Since M4, the sum is split into two parts: a checkpoint (a saved partial
    sum), plus the entries after it. See
    [Balance checkpoints](#balance-checkpoints).
  - The checkpoint is only a cache built from the entries. We can delete it
    and build it again at any time.

Example: a rider adds $15 to their wallet (a top-up). Then the rider takes a
$12 trip and uses a $2 promo.

| transaction | account            | amount |
|-------------|--------------------|-------:|
| topup       | rider_wallet       |  +1500 |
| topup       | processor_clearing |  -1500 |
| fare        | rider_wallet       |  -1000 |
| fare        | promo_expense      |   -200 |
| fare        | driver_payable     |   +900 |
| fare        | platform_revenue   |   +300 |

## Invariants and where each one is enforced

| Invariant | Application | Database |
|---|---|---|
| Each transaction sums to 0 per currency | `Validate()` | deferred constraint trigger `entries_balanced`, checked at COMMIT |
| History is append-only | no update paths exist | `BEFORE UPDATE OR DELETE` triggers raise |
| Entry currency = account currency | checked after the row lock | composite FK `(account_id, currency)` → `accounts(id, currency)` |
| A key takes effect at most once | `INSERT … ON CONFLICT DO NOTHING` | `UNIQUE (idempotency_key)` |
| Protected accounts never go negative | balance check under `SELECT … FOR NO KEY UPDATE` | (application only, see below) |
| Every entry gets an event | entries and outbox in one statement | same DB transaction |

Terms used in the table:

- **Append-only:** we only add new rows. We never change or delete old rows.
- **Deferred trigger:** a database check that runs at COMMIT time, not when
  each row is inserted. So all rows of the transaction are there when it runs.
- **Row lock:** a lock on one row. While one transaction holds it, other
  transactions that want to change that row must wait.

Where possible, each invariant is checked in two layers: the application and
the database. The database layer catches bugs in the application code.

`TestDatabaseGuards` skips the application and talks to Postgres directly. It
checks that Postgres still refuses three things:

- a commit where the entries do not add up to zero;
- an `UPDATE`;
- a `DELETE`.

## Write path (`Ledger.Post`)

Everything happens in one DB transaction at the READ COMMITTED isolation level
(each statement sees all data that was committed before it started).

1. **Claim the key.** Run
   `INSERT INTO transactions … ON CONFLICT (idempotency_key) DO NOTHING RETURNING id`.
   - If no row comes back, the key already exists. We roll back and *replay*
     (return the earlier result).
   - Replay compares the stored SHA-256 hash of the request body with the new
     one.
   - If they match, we return the original transaction with `Replayed = true`.
   - If they don't match, we return `ErrIdempotencyConflict` (HTTP 409).
2. **Lock the accounts.** Run
   `SELECT … WHERE id = ANY($1) ORDER BY id FOR NO KEY UPDATE`.
   - We always lock accounts in the same order (by `id`).
   - Because of this, two transfers on the same accounts can't deadlock. (A
     deadlock is when two transactions each wait for a lock the other one
     holds, so neither can continue.)
   - Until M4 we used `FOR UPDATE`. The weaker mode, `FOR NO KEY UPDATE`,
     still stops other writers from changing the row at the same time.
   - But it does not block the `KEY SHARE` lock. Foreign keys to `accounts`
     take that lock, for example when we upsert (insert or update) a
     checkpoint.
3. **Check.** Every account must exist, and its currency must match. Every
   payer without `allow_negative` must stay ≥ 0. We read the balance while we
   hold the lock.
4. **Write** the entries and their outbox rows in one CTE statement (one SQL
   statement with several steps).
5. **Commit.** The deferred balance trigger runs here.

### Concurrency cases (requests at the same time)

- **The same key, at the same time.**
  - The second `INSERT` waits on the unique index until the first transaction
    ends.
  - If the first one commits, the second gets no row back and replays.
  - If the first one rolls back (for example, not enough money), the second
    continues as a new request.
  - `TestConcurrentDuplicateDeliveries` sends 50 copies at once. It checks
    that exactly one write happens.
- **Different keys spending from one wallet.**
  - The row lock makes the balance checks run one at a time.
  - `TestConcurrentSpendsNeverOverdraw` sends 100 spends of $0.30 against a
    $10.00 balance. It checks that exactly 33 succeed.
  - With the lock removed, the test fails (52–54 succeed). That run proves the
    test can really catch the bug.
- **The process is killed in the middle of a transfer.**
  - Nobody sees any change until COMMIT. So a crash rolls back everything.
  - The client retries with the same key. It gets either the committed result
    or a fresh attempt.
  - M5 tested this. We killed the services and Postgres with SIGKILL while
    traffic was running ([chaos.md](chaos.md)).

### Decisions and trade-offs

- **A failed request does not use up its key.**
  - A rejected transfer (for example, not enough money) rolls back. So a
    retry is checked again from the start.
  - This is right for a wallet, because the rider may add money between
    attempts.
  - The cost: two retries with one key can get different answers (first fail,
    then succeed).
  - The other option is the Stripe way: store the error response under the
    key.
  - We should look at this again if a caller needs a failure to stay a
    failure.
- **Computing the balance costs one `SUM` per check.**
  - At 50M entries this took 1.27 s for `platform_revenue`.
  - M4 fixed it with a covering index and checkpoints. It now takes 0.02 ms.
    (A covering index holds all the columns a query needs, so the database
    does not have to read the table itself.)
  - M4 also measured monthly partitions but did not use them. See
    [M4](#scale-and-tuning-m4).
  - A `balance` column that we update would have been simpler. But it breaks
    the rule "never change a row in place". It would also make each wallet
    row a hotspot (a row that many writes fight over).
- **Pessimistic locking instead of SERIALIZABLE.**
  - Pessimistic locking means we lock rows first, before we change them.
  - A row lock costs one lock per account, and it never needs retries.
  - SERIALIZABLE (the strictest isolation level) would need a retry loop
    around every write.
  - The cost is hot accounts (accounts that almost every request writes to).
    In M4's load test, the single `platform_revenue` row limited trips to
    ~170/s.
  - We fixed it by sharding: each platform account is split into 16 shards
    (16 smaller accounts). See [M4](#scale-and-tuning-m4).
- **One outbox event per entry, with the account ID as the Kafka key.**
  - Kafka keeps the order of events for each account. Consumers of a balance
    feed need that order.
  - If a consumer needs the whole transfer at once, we can add a
    transaction-level event next to it.

## Event publishing (M2)

```
ledger.Post ──(same DB tx)──▶ outbox ──relay workers──▶ Kafka ledger.entry_posted ──▶ balance-projector ──▶ balance_projection
                                          (shard locks)    key = account_id                 (dedup by entry_id)
                                                           Protobuf, schema registry
```

This uses the transactional outbox pattern. We write each event into an
`outbox` table in the same DB transaction as the money change. A separate
relay process later reads the outbox and sends the events to Kafka. So an
event is saved if and only if the money change is saved.

### Delivery guarantee: at-least-once when sending, exactly-once in the result

- At-least-once: each event is delivered one or more times. It is never lost,
  but it can arrive twice.
- Exactly-once: the result is as if each event was applied exactly one time.

The relay marks a row as published only after Kafka has acknowledged (confirmed)
it. The relay can die after Kafka's ack but before the DB commit. Then the row
is still pending, and the relay sends it again.

No setting can close this gap:

- Kafka's idempotent producer only removes duplicate retries inside one
  producer session. (Idempotent means: sending the same thing twice has the
  same effect as sending it once.)
- A Kafka transaction can't commit together with a Postgres transaction as one
  atomic step (all or nothing).

So we split the guarantee:

- **Relay:** at-least-once. It never loses an event, because the row stays
  until Kafka acks it.
- **Consumers:** idempotent.
  - Each entry has a unique `entry_id`.
  - The projector inserts the `entry_id` into `projector_applied_entries`. In
    the same DB transaction, it applies the amount, but only if that insert
    added a new row.
  - Since M5, it does this for a whole poll (one batch of records) in one
    transaction. Before, it used one commit per entry. That was too slow once
    each commit had to wait for a synchronous standby.
  - Kafka offsets (the consumer's read position) are committed after the DB
    commit. A crash between the two makes the projector read some records
    again. The dedup table (the table that removes duplicates) catches them,
    so they have no effect.

`TestCrashAfterProduceIsAbsorbedByProjector` creates this crash on purpose
(`Config.AfterProduce` returns an error after the ack).

- At the end, the topic has every event twice.
- The projection still equals the ledger.
- If we remove the dedup check, the test fails: the balances come out doubled.

### Ordering: shard locks, not row-level SKIP LOCKED

Consumers of an account's feed need its events in the right order.

- Kafka keeps order inside one partition.
- The record key (account ID) sends all events of one account to one
  partition.
- But the relay must also *send* the events in order.

The usual pattern for an outbox with many workers is
`SELECT … FOR UPDATE SKIP LOCKED LIMIT n`. (SKIP LOCKED means: skip rows that
another worker has locked, instead of waiting.) This pattern breaks the order:

- Worker A takes rows 1–25, and worker B takes rows 26–50.
- Both workers can hold events for the same account.
- B can finish first.

We measured this failure. We did not just assume it. With the relay switched
to row-level SKIP LOCKED, `TestRelayPreservesPerAccountOrder` fails (for
example, "entry 4931 after 5226").

What we do instead:

- Each outbox row has a stored `shard` = hash(partition key) mod 16
  (migration 0002).
- A worker publishes a shard only inside a transaction that holds
  `pg_try_advisory_xact_lock(class, shard)`. (An advisory lock is a lock that
  the application defines by a number. It is not tied to a table row.)
- The worker takes the oldest pending rows of that shard, sends them to Kafka,
  marks them as published, and commits.
- Only then can the next worker take that shard.

So:

- one account → one shard → one publisher at a time → outbox order;
- the 16 shards are spread over any number of workers. If a worker can't get
  a shard's lock, it skips that shard. This is like SKIP LOCKED, but for a
  whole shard instead of one row.

For one account, the order of outbox IDs matches the commit order. This is
because `Post` locks the account rows. So two transactions on one account
insert their outbox rows one after the other.

### Trade-offs

- **A DB transaction stays open while the relay sends to Kafka.** This takes
  milliseconds locally.
  - The transaction holds only the shard's advisory lock, not ledger rows. So
    the relay never blocks `Post`.
  - The shard count limits relay parallelism (how many can work at the same
    time) to 16.
  - To raise it, we need a migration, because the modulus (the 16) is in the
    generated column.
- **One bad row blocks its whole shard.**
  - If a row can't be encoded, the relay returns an error on that shard on
    every pass. It does not skip the row.
  - Skipping it would make every consumer's view of that account wrong, with
    no warning.
  - A blocked shard shows up as growing outbox lag (events waiting longer and
    longer). Today this is logged every 10 s. In Project 3 it will be a
    Prometheus alert.
- **We keep published rows** (`published_at` is set) for audit and debugging.
  We still need to build a retention job that deletes rows older than N days.
- **Polling, not LISTEN/NOTIFY.**
  - LISTEN/NOTIFY is a Postgres feature: one session sends a message, and
    other sessions that listen get it right away.
  - Today, an idle relay checks for new rows every 100 ms.
  - A NOTIFY from `Post` would cut the delay and the load when the system is
    idle. It is an easy next step.
- **The projector is a read model, not a second ledger.** (A read model is a
  copy of the data shaped for reading.)
  - It lives in the same Postgres because that is easier. In production, it
    would live in the consuming service's own database.
  - We can rebuild it from Kafka: truncate (empty) both projector tables and
    reset the consumer group.
  - This works because the topic holds the full history. A projector that
    only dedups, with a topic that keeps data for a short time, could not do
    this.
  - The dedup table grows by one row per entry. At M4 scale, we can replace
    it with a watermark per partition (the highest offset already applied).
- **"Never loses an event" assumes a durable broker** (a Kafka server that
  does not lose data it has confirmed).
  - In M5, Redpanda in dev mode uses write caching. It acknowledged records
    and then lost them on SIGKILL.
  - The relay had already marked those rows as published. So those events
    were gone from Kafka forever.
  - Now the projector logs `ErrDataLoss` and keeps consuming. It does not
    crash again and again.
  - `outbox-relay republish -since <window>` sends the events from the outbox
    again. Dedup removes any extra copies. See
    [chaos.md](chaos.md#3-redpanda-in-dev-mode-loses-acknowledged-records).
- **`entry_id` is unique only if no commit is ever lost.**
  - We tested an asynchronous failover (switching to a standby that was behind
    the primary).
  - Some entries were lost, but they had already been published. The new
    primary gave the same IDs again to new entries.
  - The projector thought the new entries were duplicates and dropped them.
  - This is one more reason we use synchronous replication.

### Schema

- `proto/ledger/v1/events.proto` is the contract (the agreed message format).
- The `.proto` text is built into the binaries.
- At startup, it is registered in the schema registry under `<topic>-value`
  (TopicNameStrategy). (A schema registry is a service that stores message
  formats and checks that new versions don't break old readers.)
- Every message has the Confluent wire header (magic byte, schema ID, message
  index). So any Confluent-compatible consumer can decode it.
- The subject uses BACKWARD compatibility. With this, the registry rejects
  changing a field's type (`int64 amount` → `string`), and it accepts adding
  a field. `TestSchemaRegistryRejectsBreakingChange` checks this.
- Times are `int64` Unix microseconds, not `google.protobuf.Timestamp`. This
  way the registered schema has no imports that the registry must find.

## Fare service and payments (M3)

`fared` serves two gRPC services, `FareService` and `PaymentsService`
([proto/fare/v1/fare.proto](../proto/fare/v1/fare.proto)).

The same API is also available as REST/JSON through grpc-gateway. The gateway
forwards each call through the real gRPC server. So both APIs share one error
mapping and one interceptor chain (the code that runs around every call).

### Pricing

```
fare     = max(round(metered × surge) + booking_fee, minimum_fare)
metered  = base + round(per_km × km) + round(per_minute × min)
discount = min(floor(fare × promo%), promo_max)        total = fare − discount
```

Worked example. The rule is: base 250, 120/km, 30/min, fee 200, min 700. The
trip is 5.25 km and 15 min at 1.5× surge.

- Metered is 250 + 630 + 450 = 1330.
- With surge it is 1995, so surge adds 665.
- Plus the fee, the fare is 2195.
- A 20% promo with a cap of 300 takes off 300. The total is 1895.

All money is in whole cents (integers). Each division rounds half up, at one
fixed place in the calculation. So the same quote always gives the same
result, to the cent.

`TestComputeProperties` checks that:

- the breakdown always adds up to the fare;
- the fare is never below the minimum;
- more distance, time or surge never makes the fare lower;
- the rider always pays at least 1.

Other points:

- **Versioned rules.**
  - `pricing_rules` is append-only (a trigger enforces this). Its key is
    `(region, version)`.
  - Publishing a rule creates the next version. Two publishes at the same
    time get different versions.
  - A version can have an `effective_from` in the future. It is loaded early
    and turns on by itself at that time.
  - Every charge stores the `rule_version` that priced it.
- **Rule cache inside the process.**
  - Quoting never reads from Postgres.
  - The cache is a snapshot that never changes. A new snapshot replaces the
    old one in one atomic step. So readers don't need locks.
  - A trigger on `pricing_rules`/`promos` sends `NOTIFY pricing_changed`.
    Each fared instance reloads when it gets this message.
  - Measured time from publish to visible: 2–7 ms in tests (median about
    3 ms), and under 200 ms when tested by hand against the running server.
  - Notifications sent while an instance is disconnected are lost. So the
    cache also reloads on reconnect, and every minute.
- **Redis holds short-lived data.**
  - `surge:<region>`, in basis points (1 basis point = 0.01%).
    - The demand pipeline (Project 2) writes it with a TTL (time to live: the
      key is deleted after this time). So if the writer stops, surge falls
      back to 1.0×.
    - The value is limited to the rule's max.
    - If Redis is down, quotes "fail open" at 1.0× (they continue with no
      surge). We lose revenue, but riders can still ride. We chose this on
      purpose, and we log it.
  - `quote:<id>`, a locked price with a 2-minute TTL.
    - If one is lost, the rider just asks for a new quote.
    - If a quote can't be stored, that is an error, because the rider
      couldn't book it.

### Charge state machine

A state machine is a model where an object is always in one state, and only
some moves between states are allowed.

```
            authorize                capture                 refund (0..n, ≤ paid)
  (quote) ───────────▶ AUTHORIZED ─────────────▶ CAPTURED ─────────┐
                            │                        ▲             │
                            │ void                   └─────────────┘
                            ▼
                         VOIDED
```

The words:

- **Authorize:** put the money on hold.
- **Capture:** take the money for real at the end of the trip.
- **Void:** cancel the hold and give the money back.
- **Refund:** give back money that was already captured.
- **Payout:** pay the driver out to the outside world.

| Transition | Ledger legs (sum to 0) |
|---|---|
| authorize A | wallet −A, hold +A |
| capture (fare F, rider pays P = F − d, commission c) | hold −A, wallet +(A−P), driver +(F−c), revenue +c, promo_expense −d |
| void | hold −A, wallet +A |
| refund R | platform_revenue −R, wallet +R |
| payout X | driver_payable −X, processor_clearing +X |

Each transition is one Postgres transaction. It does these steps:

1. Lock the charge row.
2. Check that the move is allowed.
3. Post the ledger transfer with `ledger.PostTx`. (This is Post, but inside
   the caller's transaction. It was added in M3.)
4. Update the charge.

So the charge state and the money can never disagree.

Mutation check (we broke the code on purpose to see if a test catches it): we
moved authorize's ledger post to after the charge commit. Then
`TestInsufficientFundsIsAtomic` fails. A charge is left behind for a hold that
never happened.

- **Each rider has their own hold account** (`wallet_holds`), not one shared
  account. The ledger locks every account that a transfer touches. With one
  shared hold account, every authorization on the platform would have to run
  one at a time.
- **Idempotency.**
  - Authorize and Refund take keys from the client. The key is stored with a
    hash of the request. Same key + different body → 409.
  - Capture and Void are idempotent by state. If you repeat the same capture,
    you get the charge back. A different capture is refused.
  - Ledger keys are built from the charge (`charge:<id>:capture`). So even if
    a transition is replayed, it can't move money twice.
  - `charges.quote_id` is UNIQUE: one charge per quote, whatever keys a client
    makes up.
- **Promos.** A rider can use each promo only once (`promo_redemptions` PK).
  The row is written in the authorize transaction. It is deleted on void.
- **Capture rules.**
  - The final fare can be different from the quote (for example, a shorter
    trip).
  - If needed, the discount gets smaller so that the rider still pays ≥ 1.
  - If the rider's share is more than the hold, capture is refused. There is
    no automatic new authorization.
- **Layers of protection.**
  - The charge row lock makes transitions run one at a time.
  - Even without that lock, the database CHECK
    `refunded_amount ≤ captured_amount` stops refunding too much. We tested
    this with a mutation test.
  - A hold account also can't go negative. So if a capture and a void race
    (run at the same time), they can't both take the money.
- **Connection pool safety.**
  - Transition code uses only the connection of its own transaction.
  - Account lookups happen before the transaction opens.
  - Otherwise, every connection in the pool could be held by a transaction
    that is waiting for a second connection. Then nothing could continue.
  - Tests run with `MaxConns = 8` and dozens of goroutines. This makes sure
    the code stays safe.

### Error contract

Each gRPC error code carries a `google.rpc.ErrorInfo` reason. The gateway
turns gRPC codes into HTTP codes and puts the reason in the body.

| Reason | gRPC | HTTP |
|---|---|---|
| `INVALID_REQUEST`, `CURRENCY_MISMATCH`, `PROMO_INVALID` | InvalidArgument | 400 |
| `INSUFFICIENT_FUNDS`, `INVALID_CHARGE_STATE`, `PROMO_ALREADY_REDEEMED`, `CAPTURE_EXCEEDS_AUTHORIZATION`, `REFUND_EXCEEDS_CAPTURE` | FailedPrecondition | 400 |
| `ACCOUNT_NOT_FOUND`, `CHARGE_NOT_FOUND`, `NO_PRICING_RULE`, `QUOTE_NOT_FOUND` | NotFound | 404 |
| `IDEMPOTENCY_KEY_REUSED`, `QUOTE_ALREADY_CHARGED` | AlreadyExists | 409 |

### Known gaps (things not done yet)

- **No authentication.** Nothing checks that a wallet belongs to the
  `rider_id` in the request.
- **Ledger key namespaces.**
  - Keys sent directly to `/v1/transfers` share one namespace with keys we
    build (`charge:…`, `refund:…`, `payout:…`).
  - If a direct transfer used one of those keys by chance, the later
    transition would fail with a conflict.
  - It could never charge twice.
- **Refunds go to the wallet** (store credit). The money comes from platform
  revenue. Refunds to a card, and taking back the driver's share, are policy
  questions for later.
- **Hot accounts.** Fixed in M4. Every system account (`platform_revenue`,
  `promo_expense`, `processor_clearing`) is split into 16 shards.

## Scale and tuning (M4)

Numbers and method are in [benchmarks.md](benchmarks.md). In short, M4 added:

- a covering index `entries (account_id, id) INCLUDE (amount)`;
- balance checkpoints;
- a BRIN index on `created_at` (BRIN: a very small index that stores the
  min/max value for each block of rows; good for columns that grow with
  time);
- `jit=off`;
- account locks taken with `FOR NO KEY UPDATE`;
- every system account split into 16 shards.

We also measured monthly partitioning, and we did **not** use it. It was
slower for every query except monthly statements.

This section explains why these changes are correct.

### Balance checkpoints

`balance_checkpoints(account_id, last_entry_id, balance)` holds the sum of an
account's entries with `id ≤ last_entry_id`.

- To read a balance, we take that sum and add the entries after it.
- An account without a checkpoint just sums all its entries.
- So checkpoints are optional. We can delete them at any time.

**The risk:** a checkpoint that misses an entry.

- IDs are given at INSERT time, not at COMMIT time.
- Imagine entry 100 commits after entry 105, for the same account.
- A checkpoint taken between the two commits would set `last_entry_id = 105`.
- Then entry 100 would be in neither place: not in the checkpoint, and not in
  the entries after it.

This can't happen here, because two facts are both true:

1. `Post` locks every account it writes to until it commits. So writes to one
   account run one after another.
2. `entries.id` is an identity sequence with `CACHE 1`. So IDs follow real
   time across all sessions. With a larger cache, each session would reserve a
   block of IDs in advance. Then a later insert could get a lower ID.

So for one account, ID order is the same as commit order. Because of this,
the checkpoint refresh takes no lock, and it never slows down the main write
path.

- `TestEntriesSequenceIsUncached` fails if someone adds a sequence cache.
- `TestCheckpointDuringInFlightTransfer` keeps a transfer open, runs a
  refresh, commits the transfer, and then checks that nothing was lost.
- The upsert only moves `last_entry_id` forward. So two refreshes at the same
  time do no harm.

`ledger-maint` looks at the entries added since its last run. It refreshes the
accounts that have ≥ `CHECKPOINT_MIN_NEW_ENTRIES` (default 500) new entries.
Riders with only a few entries never get a checkpoint, and they don't need
one.

### `FOR NO KEY UPDATE`

- The checkpoint upsert has a foreign key to `accounts`. So it takes a
  `KEY SHARE` lock on the account row.
- `FOR UPDATE` conflicts with that lock. So a refresh would wait behind every
  running transfer on a hot account.
- The test above deadlocked with `FOR UPDATE`.
- `FOR NO KEY UPDATE` still stops other writers, and that is all the balance
  check needs. This is safe because account keys never change.

### Hot accounts: sharding

Sharding means splitting one thing into several smaller pieces, so that
writes are spread over them.

The problem under load:

- Every capture locked the single `platform_revenue` row.
- It held the lock until its commit's WAL flush (writing the commit to disk)
  was done.
- So only one capture could happen per flush.
- The load test stopped growing at ~170 trips/s, with 18 sessions waiting on
  that one row (tuple).

The fix: every system account (revenue, promo expense, processor clearing) is
now 16 accounts (`platform_revenue:USD:00`–`:15`). We pick one with
`fnv32a(charge_id) mod 16`.

- A refund takes revenue back from the same shard that its capture added to.
- Payouts pick a `processor_clearing` shard the same way, using the payout
  key.
- `Service.PlatformBalance` adds up all the shards. It also includes the old
  account from before M4 (if it exists), so no history is lost.
- We can add more shards, but we can't remove shards. Old shards keep their
  balances and are still added up.

Each shard still has its own checkpoint. So reading the revenue balance takes
16 index lookups instead of one. That is a fair price for raising write
throughput from ~170 trips/s to more than 800.

### Online migrations (changing the schema while the system runs)

- `CREATE INDEX CONCURRENTLY` can't run inside a transaction.
- If a migration's first line is `-- migrate:no-transaction`, we run it one
  statement at a time, outside a transaction.
- We record the migration as done only after every statement succeeds.
- Each statement is safe to run again (`IF NOT EXISTS`/`IF EXISTS`). So if
  it crashes halfway, we can just run it again.
- A problem: a failed concurrent index build leaves an `INVALID` index
  behind. `IF NOT EXISTS` would then skip it, because an index with that name
  exists.
- So a no-transaction migration refuses to run, or to record itself, while
  any invalid index exists. The operator must drop that index (by hand
  today).

Migrators wait for the lock by trying `pg_try_advisory_lock` again and again.
They do not block inside `pg_advisory_lock`. The reason:

- A blocked statement holds a snapshot (a fixed view of the data).
- A concurrent index build waits for all older snapshots to finish.
- So when several replicas started at the same time on a new, empty database,
  they deadlocked. We found this in M5
  (`TestConcurrentMigratorsOnEmptyDatabase`).

## Behaviour under failures (M5)

The method, every run and the evidence are in [chaos.md](chaos.md). The
decisions:

- **Synchronous replication.** (The primary waits until a standby has saved
  the data before it confirms the commit.)
  - With asynchronous replication and a standby 3 s behind, a failover lost
    1,431 operations that we had already confirmed to clients.
  - With synchronous replication, it lost none.
  - Production should run two standbys with
    `synchronous_standby_names = 'ANY 1 (s1, s2)'`. Then one standby can be
    down and writes still continue.
- **Fence the old primary** (stop the old primary from taking writes again).
  - `target_session_attrs=read-write` finds the new primary.
  - But it would also connect to an old primary that comes back.
  - A failover manager (Patroni with a leader lock) must make sure the old
    primary can only come back as a standby (`pg_rewind`).
- **A durable broker for the ledger topic:** RF 3, `acks=all`,
  `min.insync.replicas=2`, no write caching.
  - The outbox can repair the data if a broker loses it
    (`outbox-relay republish`).
  - But this only happens after an operator sees the projector's data-loss
    alert.
- **Clients must retry with the same key and the same body.**
  - The test client does this. In the fault runs that passed, it made 2,205
    retried calls, and nothing was applied twice.
  - Capture and void need no key. They are idempotent by charge state.

These things held under every fault, including the async runs:

- no double charges;
- the books stayed balanced;
- holds equal open charges;
- drivers were paid exactly.

Each of these invariants is enforced inside one Postgres transaction. So if
we lose the latest part of the history, the ledger is older, but still
consistent (all the rules still hold).

## Reconciliation (M6)

Details and evidence are in [reconciliation.md](reconciliation.md). The
decisions:

- **Check the clearing account, not the wallets.**
  - The processor only sees money that crosses the platform's edge: top-ups
    and payouts.
  - Those are exactly the entries on `processor_clearing`.
  - Everything else is internal. The ledger's own invariants cover it, and
    the same run checks them again.
- **The idempotency key is the shared reference.**
  - It already identifies each request uniquely.
  - We send it to the processor as the merchant reference.
  - So matching needs no extra mapping table.
- **Breaks (mismatches) are kept as state, not as a new daily diff.**
  - An item stays open across runs until it is matched.
  - A settlement that comes one day late waits inside a grace period, and
    then closes by itself.
  - A real mismatch is reported every day until a correcting entry closes it.
    After 7 days it is marked stale.
  - We never edit the ledger just to make the two sides agree.
- **A separate load check.**
  - Drift (the difference between the two sides) is always explained by
    unmatched items, because of how it is calculated. So drift can't catch a
    bug in loading the data.
  - The load gap can. It is the ledger total from `entries` minus the loaded
    items.
- **A simulator with an answer key, not hand-made test data.**
  - The simulator knows which mismatches it added.
  - Tests require the job to find exactly those mismatches, at random rates,
    and on the 50M-entry database.

## API (M1: JSON over HTTP)

| Method | Path | Notes |
|---|---|---|
| POST | `/v1/accounts` | `{kind, currency, allow_negative}` → 201 |
| GET | `/v1/accounts/{id}` | |
| GET | `/v1/accounts/{id}/balance` | |
| POST | `/v1/transfers` | `Idempotency-Key` header required. 201 = new, 200 + `Idempotent-Replayed: true` = replay |

Errors:

- 400: invalid request, or currency mismatch;
- 404: unknown account;
- 409: key reused with a different body;
- 422: not enough money (insufficient funds).
