# Benchmarks (M4)

All numbers below come from `make bench` and `make loadtest`. Their raw
output goes to `out/`, which is not committed to git. Medians and percentiles
are shown exactly as measured. We did not round them to make the service look
better.

## Setup

| | |
|---|---|
| Machine | one laptop: AMD Ryzen 9 7845HX (24 threads), 16 GB RAM |
| Runtime | Docker Desktop 29.1 on WSL2; every process (Postgres, Redis, servers, k6) on the same box |
| Postgres | 16.16, `shared_buffers=2GB`, `work_mem=32MB`, `random_page_cost=1.1`, `jit=off`, rest in [docker-compose.yml](../docker-compose.yml) |
| Load tool | k6 (`grafana/k6`), constant-arrival-rate, 30 s per run |

"Constant-arrival-rate" means k6 starts a fixed number of new requests every
second. It does not wait for old requests to finish first.

Limits to keep in mind when you read the numbers:

- k6 and the servers use the same CPUs. So at high request rates, the slow
  tail of the results partly shows k6's own slowness, not only the server's.
  We removed one run (gRPC at 4000/s) for this reason.
- Each load number comes from one 30 s run. It is not an average of several
  runs. So if two p99 numbers differ by less than about 20%, treat the
  difference as random noise.
- The query benchmarks run "warm" (data is already in memory). We do 2
  warm-up runs first. Then we take the median (middle value) of 9 runs.

## 1. Ledger queries at 50M entries

### Data

`ledger-bench seed` writes 365 days of history directly into Postgres:

- It uses one `generate_series` statement per day.
- It drops the secondary indexes during the load and rebuilds them after.
  (This makes the load faster.)

What it creates:

- 1,000,000 riders, 100,000 drivers, one `platform_revenue` account and one
  `processor_clearing` account.
- A mix of events:
  - 70% trip capture (3 legs, i.e. 3 entries)
  - 25% top-up (2 legs)
  - 5% payout (2 legs)
- Uneven activity. We use `random()^2` for riders and `random()^1.5` for
  drivers. So a few accounts get many more entries than others, like in real
  data.
- **49,999,341 entries** (4.4 GB) and their transactions (1.6 GB). This took
  5 m 55 s. Before it finishes, the seed checks that all entries add up to 0.

### Before / after

- `baseline` is the M3 schema.
- `tuned` is migration
  [0004](../internal/db/migrations/0004_ledger_tuning.sql) plus balance
  checkpoints.
- Times are medians in ms, measured on the server with
  `EXPLAIN (ANALYZE, BUFFERS)`. (This Postgres command really runs the query
  and reports its plan, its time, and how many buffers it used. A buffer is
  one 8 kB page of data.)

| Query | Baseline | Tuned | Plan change |
|---|---:|---:|---|
| balance, typical rider | 0.018 | 0.029 | checkpoint + short tail instead of summing all rows |
| balance, busiest rider | 10.07 | **0.017** | 17,333 → 6 buffers |
| balance, `platform_revenue` | 1,271.7 | **0.019** | 589k buffers (579k read from disk) → 6 |
| last 50 entries, busiest rider | 37.4 | **0.026** | was walking `entries_pkey` backwards; now `(account_id, id)` |
| one month, typical driver | 0.038 | 0.971 | **regression**, see below |
| one day's totals by kind | 858.9 | **51.1** | seq scan of 50M rows → BRIN range on both tables |
| transaction by idempotency key (control) | 0.012 | 0.012 | unchanged |

Notes on the table:

- A "seq scan" (sequential scan) means Postgres reads every row of the table.
- The last row is a "control". It is a query the changes did not target. We
  keep it only for comparison.

What changed:

1. **Covering index `entries (account_id, id) INCLUDE (amount)`.**
   - A covering index holds all the columns a query needs. So Postgres does
     not have to read the table itself.
   - It replaces the old `entries (account_id)` index.
   - Now the balance tail and the "recent activity" query become index-only
     scans in entry order. (An index-only scan reads only the index, never
     the table.)
2. **Balance checkpoints.**
   - `balance_checkpoints` stores `(account_id, last_entry_id, balance)`.
   - A checkpoint is a saved balance up to a certain entry.
   - To read a balance, we take the checkpoint and add the entries that came
     after it.
   - `ledger-maint` refreshes only accounts with ≥ 500 new entries. At 50M
     rows, that was 157 accounts, and refreshing them took 8 s.
   - Why this gives the correct balance:
     [design.md](design.md#balance-checkpoints).
3. **BRIN index on `created_at`** for entries and transactions.
   - BRIN (Block Range Index) is a very small index. For each group of pages,
     it stores only the smallest and largest value.
   - We use 128 pages per range. Each BRIN index is a few hundred kB.
   - Rows are added in time order. So BRIN can skip most of the table, and it
     costs almost nothing on writes.
4. **`jit=off`.**
   - JIT (just-in-time compilation) turns a query into machine code before it
     runs. This only helps big, long queries.
   - With JIT on, the planner compiled the checkpoint query, because it
     guessed the query would return many rows.
   - That added about 4 ms to a query that runs in 0.02 ms.
   - The ledger is OLTP (many small, fast transactions). Nothing here gets
     faster with JIT.

**The monthly statement got slower (0.04 → 0.97 ms). We accept this.** A
slower result after a change is called a regression. Here is why it happened
and why it is OK:

- We dropped the `entries (account_id)` index.
- So now this query uses a BitmapAnd. That means Postgres combines the
  covering index and the BRIN index.
- It is still under 1 ms. It is also not on a hot path (code that runs very
  often).
- BRIN with 32 pages per range made it slower. That is why the index uses 128.
- If statements ever become a hot path, the fix is an
  `(account_id, created_at)` index. The cost: one more index to update on
  every write.

We built the indexes with `CREATE INDEX CONCURRENTLY` on the 50M table:

- It took 52 s cold (data not in memory) and 25 s warm.
- Writes keep working during the build. See the no-transaction migration mode
  in [migrate.go](../internal/db/migrate.go).

### Monthly partitioning: measured, not used

Partitioning means splitting one big table into smaller tables, here one per
month.

`ledger-bench partition` copies the 50M entries into 13 monthly partitions
with the same indexes. This took 37.5 s. Then it runs the same queries:

| Query | Tuned | Partitioned |
|---|---:|---:|
| balance (all three) | 0.017–0.029 | 0.050–0.058 |
| last 50 entries | 0.026 | 0.088 |
| one month, typical driver | 0.971 | **0.014** |
| one day's totals by kind | 51.1 | 73.7 |

What we found:

- Partitioning makes the per-account queries slower. Any query that does not
  filter by time has to check 13 indexes (one per partition).
- It also makes the reconciliation query slower.
- It is faster only for the monthly statement.
- It also adds a cost to every write: the primary key must include the
  partition key.

**Decision: don't partition now.** We will look at it again when we need to
remove or archive old data. At that point it is worth it: removing an old
partition is much cheaper than deleting 50M rows.

## 2. Quotes: in-process rule cache on vs off

`loadtest/quotes.js` sends `POST /v1/quotes` over REST at a constant arrival
rate.

- Each quote reads the pricing rule and the surge value (from Redis). Then it
  writes the quote to Redis.
- With the cache on, the pricing rule is kept in the server's memory.
- "Cache off" (`PRICING_CACHE=off`) reads the rule from Postgres on every
  request.

In the table:

- p50 = half of the requests were faster than this.
- p95 = 95% of the requests were faster than this.
- p99 = 99% of the requests were faster than this. This shows the slow
  "tail".

| Rate | Cache on p50 / p95 / p99 (ms) | Cache off p50 / p95 / p99 (ms) |
|---|---|---|
| 1000/s | 0.87 / 1.24 / 2.86 | 1.00 / 1.37 / 4.07 |
| 2000/s | 0.86 / 1.20 / 16.9 | 1.05 / 1.46 / 16.6 |
| 4000/s | 0.92 / 1.34 / 29.5 | 1.15 / 1.68 / 24.8 |

- All 210k requests in each column succeeded. No iterations were dropped. (A
  dropped iteration is a request k6 wanted to send but could not.)
- gRPC directly at 1000/s: p50 0.74, p95 1.15, p99 3.76 ms.
- At 4000/s over gRPC, k6 itself was overloaded (2,686 dropped iterations).
  So we do not report that run as a server number.

What the cache gives us:

- It saves 0.13–0.23 ms at the median and at p95. That is one round trip to
  Postgres.
- At this scale, the main reason to keep the cache is not speed. It is that
  quotes no longer touch Postgres at all.

**Open question: the p99 tail above 1000/s.**

- From 2000/s and up, p99 jumps to 17–30 ms. This happens with the cache on
  and with it off. So the cause is not the rule lookup.
- In the same run, fared's own handler timings had p99 6 ms (p99.9 61 ms).
- So the rest of the time is spent outside the handler. Possible causes: the
  REST → gRPC gateway step, Go garbage collection (GC), or k6 using the same
  CPUs.
- We tested one idea and it was wrong: request logging. Setting
  `LOG_LEVEL=warn` did not change the tail.
- Next step: run k6 on a separate machine before tuning anything.

## 3. Trips: quote → authorize → capture

`loadtest/trips.js` uses 2,000 wallets with money and 500 drivers. Each
iteration does three steps:

1. Quote a trip.
2. Authorize it: one ledger transfer that puts the money on hold.
3. Capture it: one transfer with 3–4 legs. The money goes to the driver, to
   platform revenue and, if there is a promo, to promo expense.

So each trip creates two ledger transactions.

Throughput below means how many trips per second the system actually
finished.

### Before: one `platform_revenue` account

| Rate | Completed | Dropped | Authorize p50 / p99 | Capture p50 / p99 |
|---|---:|---:|---|---|
| 100/s | 3,000 | 0 | 7.8 / 12.0 ms | 5.1 / 9.5 ms |
| 200/s | 6,000 | 0 | 6.7 / 12.8 ms | 6.9 / 30.4 ms |
| 400/s | 8,272 | 3,729 | 3.4 / 5.2 **s** | 2.8 / 3.2 **s** |
| 800/s | 9,753 | 14,248 | 5.9 / 10.3 **s** | 5.1 / 7.4 **s** |

Throughput stopped growing at about 165–175 trips/s. This was a hot row
problem (lock contention): many transactions waited to lock the same single
row.

What we saw in `pg_stat_activity` during the 800/s run:

- 17–20 sessions were waiting on `Lock:tuple` (a lock on one row).
- All 18 blocked row locks were on the single `platform_revenue` account
  row.
- The session holding the lock was in `IO:WALSync`. That means it was waiting
  for its commit to be written to disk (the WAL, write-ahead log).

Why this limits speed:

- Every capture locks that row (`FOR NO KEY UPDATE`).
- It keeps the lock until its commit is written to disk.
- So the platform could do at most one capture per WAL flush (one disk
  write).

Authorizes never touch that row. Most likely they were slow because they
waited for database connections from the pool. The blocked captures were
holding those connections.

### After: 16 shards per platform account

Sharding here means splitting one account into many smaller accounts, so
writes spread out and do not wait for the same lock.

- `platform_revenue` and `promo_expense` are each split into 16 accounts
  (`platform_revenue:USD:00` … `:15`).
- A capture picks its shard with `fnv32a(charge_id) mod 16`.
- A refund goes to the same shard as its capture. So a refund never needs to
  lock a shard that its capture did not touch.
- Reported revenue is the sum of all shards (`Service.PlatformBalance`).

| Rate | Completed | Dropped | Authorize p50 / p99 | Capture p50 / p99 |
|---|---:|---:|---|---|
| 100/s | 3,001 | 0 | 7.9 / 11.8 ms | 5.1 / 7.9 ms |
| 200/s | 6,000 | 0 | 6.7 / 12.9 ms | 6.3 / 9.1 ms |
| 400/s | 12,001 | 0 | 6.8 / 14.6 ms | 6.8 / 11.7 ms |
| 800/s | 24,001 | 0 | 7.5 / 21.5 ms | 6.9 / 20.6 ms |
| 1600/s | 41,639 | 6,361 | 1.46 / 2.26 **s** | 1.27 / 1.82 **s** |

Results:

- 800 trips/s (1,600 ledger transactions/s) now runs with p99 around 21 ms
  and no failures.
- The new limit is about 1,390 trips/s on this machine.
- We have not profiled it yet. k6, two servers and Postgres all run on one
  laptop. So the limit may be CPU, not locking.

## Reproducing

```sh
make bench                                                   # ~15 min, ~15 GB disk; writes out/bench/*.json
make loadtest SCENARIO=quotes NAME=quotes-cache-on-1000 ARGS="RATE=1000 DURATION=30s"
make loadtest SCENARIO=quotes NAME=quotes-cache-off-1000 ARGS="RATE=1000 DURATION=30s PRICING_CACHE=off"
make loadtest SCENARIO=trips  NAME=trips-800            ARGS="RATE=800 DURATION=30s LOG_LEVEL=warn"
```

Load tests write ledger entries. During the run, nothing sends out their
outbox rows. So:

- Run `make relay` after the load test.
- If you don't, `TestRelayPreservesPerAccountOrder` must publish tens of
  thousands of leftover rows within its 60 s time limit. It fails.
