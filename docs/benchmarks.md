# Benchmarks (M4)

All numbers below were produced by `make bench` and `make loadtest` (raw
output goes to `out/`, which is not committed). Medians and percentiles are as measured, not
rounded in the service's favour.

## Setup

| | |
|---|---|
| Machine | one laptop: AMD Ryzen 9 7845HX (24 threads), 16 GB RAM |
| Runtime | Docker Desktop 29.1 on WSL2; every process (Postgres, Redis, servers, k6) on the same box |
| Postgres | 16.16, `shared_buffers=2GB`, `work_mem=32MB`, `random_page_cost=1.1`, `jit=off`, rest in [docker-compose.yml](../docker-compose.yml) |
| Load tool | k6 (`grafana/k6`), constant-arrival-rate, 30 s per run |

Caveats that matter when reading the numbers:

- k6 competes with the servers for the same CPUs, so high-rate tails partly
  measure the load generator. One run (gRPC at 4000/s) is excluded for that
  reason.
- Each load figure is one 30 s run, not a mean of several. Treat differences
  under ~20% at p99 as noise.
- The query benchmarks run warm: 2 warm-up runs, then the median of 9.

## 1. Ledger queries at 50M entries

### Data

`ledger-bench seed` writes 365 days of history straight into Postgres (one
`generate_series` statement per day, secondary indexes dropped during the load
and rebuilt after):

- 1,000,000 riders, 100,000 drivers, one `platform_revenue` and one
  `processor_clearing` account
- event mix: 70% trip capture (3 legs), 25% top-up (2 legs), 5% payout (2 legs)
- skewed popularity (`random()^2` for riders, `random()^1.5` for drivers), so a
  few accounts are heavy, as in real data
- **49,999,341 entries** (4.4 GB) and their transactions (1.6 GB), in 5 m 55 s.
  The seed checks that all entries sum to 0 before it finishes.

### Before / after

`baseline` is the M3 schema. `tuned` is migration
[0004](../internal/db/migrations/0004_ledger_tuning.sql) plus balance
checkpoints. Times are server-side `EXPLAIN (ANALYZE, BUFFERS)` medians in ms.

| Query | Baseline | Tuned | Plan change |
|---|---:|---:|---|
| balance, typical rider | 0.018 | 0.029 | checkpoint + short tail instead of summing all rows |
| balance, busiest rider | 10.07 | **0.017** | 17,333 → 6 buffers |
| balance, `platform_revenue` | 1,271.7 | **0.019** | 589k buffers (579k read from disk) → 6 |
| last 50 entries, busiest rider | 37.4 | **0.026** | was walking `entries_pkey` backwards; now `(account_id, id)` |
| one month, typical driver | 0.038 | 0.971 | **regression**, see below |
| one day's totals by kind | 858.9 | **51.1** | seq scan of 50M rows → BRIN range on both tables |
| transaction by idempotency key (control) | 0.012 | 0.012 | unchanged |

What changed:

1. **Covering index `entries (account_id, id) INCLUDE (amount)`.** It replaces
   `entries (account_id)`. Balance tails and "recent activity" become
   index-only scans in entry order.
2. **Balance checkpoints.** `balance_checkpoints` stores `(account_id,
   last_entry_id, balance)`. A balance read is the checkpoint plus the sum of
   entries after it. `ledger-maint` refreshes only accounts with ≥ 500 new
   entries (157 accounts at 50M rows, refreshed in 8 s). Correctness argument:
   [design.md](design.md#balance-checkpoints).
3. **BRIN on `created_at`** for entries and transactions (128 pages per range,
   a few hundred kB each). Rows are appended in time order, so BRIN prunes
   well, at almost no write cost.
4. **`jit=off`.** With JIT on, the planner compiled the checkpoint query
   because of its large row estimate. That added about 4 ms to a query that
   runs in 0.02 ms. The ledger is OLTP; nothing here benefits from JIT.

The **monthly statement regression** (0.04 → 0.97 ms) is accepted. Dropping
`entries (account_id)` sends this query to a BitmapAnd of the covering index
and BRIN. It is still under 1 ms and is not on a hot path. BRIN with 32 pages
per range made it worse, which is why the index uses 128. If statements become
a hot path, the fix is an `(account_id, created_at)` index, at the cost of
another index on every write.

Building the indexes with `CREATE INDEX CONCURRENTLY` on the 50M table took
52 s cold and 25 s warm. Writes keep flowing during the build (see the
no-transaction migration mode in [migrate.go](../internal/db/migrate.go)).

### Monthly partitioning: measured, not adopted

`ledger-bench partition` copies the 50M entries into 13 monthly partitions
with the same indexes (37.5 s), then runs the same queries:

| Query | Tuned | Partitioned |
|---|---:|---:|
| balance (all three) | 0.017–0.029 | 0.050–0.058 |
| last 50 entries | 0.026 | 0.088 |
| one month, typical driver | 0.971 | **0.014** |
| one day's totals by kind | 51.1 | 73.7 |

Partitioning makes the per-account queries slower, because every query that
isn't time-bounded probes 13 indexes. It also makes the reconciliation query
slower. It only wins the monthly statement. It also costs something on every
write: the primary key has to include the partition key. **Decision: don't
partition now.** Revisit when retention or archiving is needed, because
detaching an old partition is much cheaper than deleting 50M rows.

## 2. Quotes: in-process rule cache on vs off

`loadtest/quotes.js`: `POST /v1/quotes` over REST at a constant arrival rate.
Each quote reads the pricing rule and surge (Redis) and writes the quote to
Redis. "Cache off" (`PRICING_CACHE=off`) reads the rule from Postgres on every
request.

| Rate | Cache on p50 / p95 / p99 (ms) | Cache off p50 / p95 / p99 (ms) |
|---|---|---|
| 1000/s | 0.87 / 1.24 / 2.86 | 1.00 / 1.37 / 4.07 |
| 2000/s | 0.86 / 1.20 / 16.9 | 1.05 / 1.46 / 16.6 |
| 4000/s | 0.92 / 1.34 / 29.5 | 1.15 / 1.68 / 24.8 |

All 210k requests in each column succeeded, with no dropped iterations. gRPC
direct at 1000/s: p50 0.74, p95 1.15, p99 3.76 ms. At 4000/s over gRPC, k6
itself saturated (2,686 dropped iterations), so that run is not reported as a
server number.

The cache saves 0.13–0.23 ms at the median and p95: one Postgres round trip.
At this scale the cache is worth having mainly because it takes Postgres off
the quote path entirely, not because of the latency.

**Open: the p99 tail above 1000/s.** From 2000/s up, p99 jumps to 17–30 ms
with the cache on or off, so the cause is not the rule lookup. fared's own
handler timings over the same run had p99 6 ms (p99.9 61 ms). The rest is
outside the handler: the REST → gRPC gateway hop, Go GC, or k6 sharing the
CPUs. One hypothesis was tested and rejected: request logging (`LOG_LEVEL=warn`
did not change the tail). The next step is to run k6 on a separate machine
before tuning anything.

## 3. Trips: quote → authorize → capture

`loadtest/trips.js`: 2,000 funded wallets and 500 drivers. Each iteration
quotes a trip, authorizes it (one ledger transfer into a hold) and captures it
(one 3–4-leg transfer to driver, platform revenue and, with a promo, promo
expense). That is two ledger transactions per trip.

### Before: one `platform_revenue` account

| Rate | Completed | Dropped | Authorize p50 / p99 | Capture p50 / p99 |
|---|---:|---:|---|---|
| 100/s | 3,000 | 0 | 7.8 / 12.0 ms | 5.1 / 9.5 ms |
| 200/s | 6,000 | 0 | 6.7 / 12.8 ms | 6.9 / 30.4 ms |
| 400/s | 8,272 | 3,729 | 3.4 / 5.2 **s** | 2.8 / 3.2 **s** |
| 800/s | 9,753 | 14,248 | 5.9 / 10.3 **s** | 5.1 / 7.4 **s** |

Throughput flattened at ~165–175 trips/s. During the 800/s run,
`pg_stat_activity` showed 17–20 sessions waiting on `Lock:tuple`, all 18
blocked tuple locks on the single `platform_revenue` account row, and the
holder in `IO:WALSync`. Every capture takes that row's lock (`FOR NO KEY
UPDATE`) and holds it until its commit is flushed. The platform could
therefore take at most one capture per WAL flush. Authorizes never touch
that row; they were most likely slowed by waiting for pool connections held
by the blocked captures.

### After: 16 shards per platform account

`platform_revenue` and `promo_expense` are each split into 16 accounts
(`platform_revenue:USD:00` … `:15`). A capture picks the shard with
`fnv32a(charge_id) mod 16`. Its refund lands on the same shard, so a refund
never needs to lock a shard its capture didn't touch. Reported revenue is the
sum over shards (`Service.PlatformBalance`).

| Rate | Completed | Dropped | Authorize p50 / p99 | Capture p50 / p99 |
|---|---:|---:|---|---|
| 100/s | 3,001 | 0 | 7.9 / 11.8 ms | 5.1 / 7.9 ms |
| 200/s | 6,000 | 0 | 6.7 / 12.9 ms | 6.3 / 9.1 ms |
| 400/s | 12,001 | 0 | 6.8 / 14.6 ms | 6.8 / 11.7 ms |
| 800/s | 24,001 | 0 | 7.5 / 21.5 ms | 6.9 / 20.6 ms |
| 1600/s | 41,639 | 6,361 | 1.46 / 2.26 **s** | 1.27 / 1.82 **s** |

800 trips/s (1,600 ledger transactions/s) now runs with p99 around 21 ms and
no failures. The new ceiling is about 1,390 trips/s on this machine. It has
not been profiled yet; with k6, two servers and Postgres on one laptop, it may
be CPU rather than locking.

## Reproducing

```sh
make bench                                                   # ~15 min, ~15 GB disk; writes out/bench/*.json
make loadtest SCENARIO=quotes NAME=quotes-cache-on-1000 ARGS="RATE=1000 DURATION=30s"
make loadtest SCENARIO=quotes NAME=quotes-cache-off-1000 ARGS="RATE=1000 DURATION=30s PRICING_CACHE=off"
make loadtest SCENARIO=trips  NAME=trips-800            ARGS="RATE=800 DURATION=30s LOG_LEVEL=warn"
```

Load tests write ledger entries, and nothing relays their outbox rows during
the run. Run `make relay` afterwards. Otherwise `TestRelayPreservesPerAccountOrder`
has to publish tens of thousands of leftover rows inside its 60 s deadline,
and it fails.
