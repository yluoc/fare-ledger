# fare-wallet-ledger

A ride-hailing fare and payments service in Go: versioned pricing with live
surge, a charge lifecycle (authorize, capture, void, refund, payout) over gRPC
and REST, all on a double-entry wallet ledger in Postgres. Writes are idempotent, history is append-only, and
events go to Kafka through a transactional outbox, as Protobuf registered in a
schema registry.

Design, invariants and trade-offs are in [docs/design.md](docs/design.md);
measurements in [docs/benchmarks.md](docs/benchmarks.md), fault-injection
results in [docs/chaos.md](docs/chaos.md) and reconciliation in
[docs/reconciliation.md](docs/reconciliation.md).

## Run it

Needs Docker only. Go runs in a container; if you install Go 1.26+, prefix
commands with `GO=go`.

```sh
make test       # starts Postgres (:55432), Redpanda (Kafka :29092, registry :28081) and Redis (:26379); all tests with -race
make run        # ledger API on http://localhost:8080
make fared      # fare + payments: gRPC :9090, REST :8081
make relay      # publishes the outbox to Kafka topic ledger.entry_posted
make projector  # consumes it into the balance_projection table
make maint      # refreshes balance checkpoints for busy accounts every 30 s
make bench      # 50M-entry database, EXPLAIN ANALYZE before/after (~15 min, ~15 GB disk)
make loadtest SCENARIO=trips NAME=trips-800 ARGS="RATE=800 DURATION=30s"   # k6; also quotes, quotes_grpc
make chaos SCENARIO=failover-sync   # fault injection on a primary+standby stack, then invariant checks
make recon DATE=2026-12-15          # simulated settlement file + nightly reconciliation; report in reports/
make recon-bench                    # reconcile 6 days of the 50M benchmark database
```

```sh
W=$(curl -s -XPOST localhost:8080/v1/accounts -d '{"kind":"rider_wallet","currency":"USD"}' | jq -r .id)
C=$(curl -s -XPOST localhost:8080/v1/accounts -d '{"kind":"processor_clearing","currency":"USD","allow_negative":true}' | jq -r .id)
curl -i -XPOST localhost:8080/v1/transfers -H 'Idempotency-Key: topup-1' \
  -d '{"kind":"topup","currency":"USD","legs":[{"account_id":"'$W'","amount":1500},{"account_id":"'$C'","amount":-1500}]}'
# Send it again: 200 with Idempotent-Replayed: true, and the balance is still 1500.
curl -s localhost:8080/v1/accounts/$W/balance
```

A trip over REST (`fared`), with a funded wallet `$W` and a driver account `$D`:

```sh
curl -XPOST localhost:8081/v1/pricing-rules -d '{"rule":{"region":"nyc","currency":"USD","base_fare":250,"per_km":120,"per_minute":30,"minimum_fare":700,"booking_fee":200,"max_surge_bps":30000,"commission_bps":2500}}'
docker compose exec redis redis-cli SET surge:nyc 15000 EX 600          # 1.5x
curl -XPOST localhost:8081/v1/quotes  -d '{"region":"nyc","distance_meters":5250,"duration_seconds":900,"rider_id":"r1"}'   # fare 2195
curl -XPOST localhost:8081/v1/charges -d '{"idempotency_key":"trip-1","quote_id":"<id>","rider_id":"r1","wallet_account_id":"'$W'"}'
curl -XPOST localhost:8081/v1/charges/<charge>/capture -d '{"driver_account_id":"'$D'"}'
```

gRPC reflection is on, so `grpcurl -plaintext localhost:9090 list` works.

## Layout

```
cmd/ledgerd/            ledger HTTP server, graceful shutdown
cmd/fared/              fare + payments: gRPC, REST gateway, health, reflection
cmd/outbox-relay/       outbox → Kafka publisher (N workers)
cmd/balance-projector/  Kafka consumer → balance read model
cmd/ledger-maint/       balance checkpoint refresher
cmd/ledger-bench/       50M-entry seeder, EXPLAIN ANALYZE runner, partitioning experiment
loadtest/               k6 scenarios (quotes REST/gRPC, full trips) and runner script
cmd/chaos/              chaos workload (retrying gRPC client) and invariant verifier
chaos/                  chaos stack (Postgres primary + standby, Redpanda, services) and fault script
cmd/reconcile/          nightly reconciliation job (report, drift, issue filing)
cmd/processor-sim/      simulated processor settlement files with an answer key
internal/recon/         loading, matching, report, issue filers (GitHub, file)
proto/                  API and event schemas (source of truth; `make proto` regenerates gen/)
gen/                    generated Go code (committed)
internal/db/            embedded SQL migrations + advisory-locked runner
internal/ledger/        posting, idempotency, locking, balances (+ tests)
internal/events/        Protobuf + schema-registry codec, outbox payload mapping
internal/outbox/        shard-locked relay (+ Kafka integration tests)
internal/projector/     idempotent consumer
internal/pricing/       fare math, versioned rules, LISTEN/NOTIFY cache, surge + quotes in Redis
internal/payments/      charge state machine and payouts on ledger.PostTx
internal/grpcapi/       gRPC services, error → status mapping, gateway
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
| `TestComputeProperties` | property test: breakdown sums to the fare, fare ≥ minimum and monotonic in distance/time/surge, rider pays ≥ 1 |
| `TestCacheReloadsOnNotify` | a published rule reaches a running cache via NOTIFY (2–7 ms measured), with periodic refresh off |
| `TestAuthorizeCaptureWithPromo` | the worked example end to end, including every ledger leg of the capture |
| `TestQuoteChargedOnce` | 10 different keys racing for one quote → 1 charge |
| `TestInsufficientFundsIsAtomic` | a failed authorize leaves no charge or promo redemption; the quote stays usable |
| `TestCaptureVoidRace` | concurrent captures and voids → one terminal state per charge, every hold empty, wallet paid exactly for the captures |
| `TestConcurrentRefundsNeverExceedCapture` | 20 × 100 refunds on 1700 paid → exactly 17 succeed |
| `TestPayoutsNeverOverdraw` | 10 × 400 payouts on 1500 earned → exactly 3 succeed |
| `TestCheckpointedBalanceMatchesSum` | checkpoint + tail equals the raw sum, before and after new entries |
| `TestCheckpointDuringInFlightTransfer` | a checkpoint taken while a transfer is uncommitted loses nothing once it commits |
| `TestEntriesSequenceIsUncached` | the entry ID sequence has `CACHE 1`, which the checkpoint argument depends on |
| `TestRevenueShards` | 12 captures spread over ≥ 3 revenue shards; a refund debits its capture's shard; the summed platform balance matches |
| `TestDBSourceMatchesCache` | cache-off pricing (straight from Postgres) gives the same rules as the cache |
| `TestConcurrentMigratorsOnEmptyDatabase` | 4 replicas migrating a new database at once: no deadlock, no invalid index |
| `TestApplyBatchDeduplicates` | duplicates within one projector batch and across batches each count once |
| `TestMatchFindsExactlyWhatWasInjected` | property test: reconciliation finds exactly the discrepancies the simulated processor injected; late settlements never become breaks |
| `TestJobAcrossDays` | the nightly job over 4 days on a fresh DB: breaks = answer key, load gap 0, re-runs change and file nothing, a booked chargeback closes its break |
| `TestRESTAndGRPCEndToEnd` | the trip flow over REST and gRPC, including HTTP status + reason for each error class |

Mutation checks (each change made on purpose, test seen failing, change reverted):

| Change | Test that catches it |
|---|---|
| drop the account row lock | overdraw test: 52–54 of 100 spends succeed instead of 33 |
| relay uses row-level `FOR UPDATE SKIP LOCKED` instead of shard locks | order test: "entry 4931 after 5226" |
| projector skips its dedup check | crash test: projection −6668 vs ledger −3334 |
| charge row lock (`FOR UPDATE`) removed | refund test: concurrent refunds hit the `refunded ≤ captured` CHECK (the backstop also rolled the money back) |
| authorize posts to the ledger after committing the charge | atomicity test: failed authorize leaves an orphan charge holding the quote |
| balance tail reads `id >= last_entry_id` (double-counts one entry) | both checkpoint tests: "balance 217, raw 117" |
| projector skips its in-batch dedup | batch test: "balance 210 over 4 entries, want 105 over 2" |
| matcher stops flagging a second row for an already-matched key | reconciliation property test: "injected k-0-10 duplicate_in_processor not found" |
| migrators wait in `pg_advisory_lock` again (pre-M5) | migrator test: "deadlock detected" on 3 of 3 runs, one leaving an invalid index |
| account lock back to `FOR UPDATE` | in-flight checkpoint test deadlocks (checkpoint FK's `KEY SHARE` waits on the lock) |

## Numbers

One laptop (Ryzen 9 7845HX, 16 GB, Docker Desktop on WSL2), with k6 on the
same machine. Method, caveats and full tables: [docs/benchmarks.md](docs/benchmarks.md).

**Ledger queries at 50M entries** (median ms, `EXPLAIN ANALYZE`, warm):

| Query | Before | After |
|---|---:|---:|
| `platform_revenue` balance | 1,271.7 | 0.019 |
| busiest rider balance | 10.07 | 0.017 |
| last 50 entries, busiest rider | 37.4 | 0.026 |
| one day's totals by kind (reconciliation) | 858.9 | 51.1 |
| one month, typical driver | 0.038 | 0.971 (accepted regression) |

**Trips** (quote → authorize → capture, 30 s at constant arrival rate):

| Rate | One revenue account | 16 revenue shards |
|---|---|---|
| 200/s | capture p50 6.9, p99 30.4 ms | p50 6.3, p99 9.1 ms |
| 400/s | saturated at ~170/s, p99 3.2 s | p50 6.8, p99 11.7 ms |
| 800/s | saturated, p99 7.4 s | p50 6.9, p99 20.6 ms |

The new ceiling is about 1,390 trips/s and hasn't been profiled yet.

**Quotes** (REST, p50 / p99 ms): at 1000/s, 0.87 / 2.86 with the rule cache
and 1.00 / 4.07 without. From 2000/s up, p99 is 17–30 ms either way. That tail
is outside the handler (server-side p99 is 6 ms) and is still open.

**Chaos** ([docs/chaos.md](docs/chaos.md)): 24 retrying clients run trips
while services are SIGKILLed, Postgres is frozen or failed over, and Kafka
is killed. With synchronous replication and a durable broker, every run
passed every check: no double charges, no lost acknowledgements, books
balanced, projection equal to the ledger. Asynchronous replication with a
lagging standby lost 1,431 acknowledged operations in one failover (no
double charges even then); Redpanda's dev-mode write caching lost 210
acknowledged events, which the outbox re-sent.

**Reconciliation** ([docs/reconciliation.md](docs/reconciliation.md)): six
nights of the 50M-entry database (~15,200 processor movements a day, ~2.4%
with injected discrepancies). It found all 311 injected breaks with no false
positives, in ~3 s a night.

Trade-offs taken: monthly partitioning was measured and rejected (slower on
every query but statements), BRIN instead of a time B-tree, JIT off, and every
system account sharded 16 ways (16 probes to read revenue in exchange for
about 8× the peak trip throughput).

## Use of AI tools

Claude Code wrote the first versions of M1–M6. They were verified by the
integration tests above, run against real Postgres and Redpanda with the race
detector, by the mutation checks, and by manual runs (curl against the API;
relay and projector binaries against a live outbox; a full trip through
`fared` with curl, including a rule change picked up live).

For M4, every number in this README comes from a JSON file in `docs/bench/`
written by the benchmark itself, not copied from a model's output. Each tuning
claim was checked against a plan change (index used, buffers touched). The
trip-throughput diagnosis was made from `pg_stat_activity`/`pg_locks` during a
saturated run, and the fix was confirmed by re-running the same load. Two
AI-proposed explanations were tested and rejected: request logging as the
cause of the quote p99 tail, and a first checkpoint design whose correctness
argument was wrong (replaced by the one in the design doc, which has a test
for each of its premises).

For M5, each fix came from a chaos run that failed. The failing run's report
was kept and the scenario was re-run after the fix. The migration-deadlock test was
written before the fix and seen failing (3 of 3 runs). The batch-dedup test
was written after its fix, then checked by removing the in-batch dedup: it
failed with balances doubled. A harness bug was also caught this way: the
script restarted the killed primary, so the first failover runs reported
massive loss even with synchronous replication. It was found by checking
which node the verifier was actually reading, not by accepting the
"synchronous replication loses data" conclusion.

For M6, correctness is measured against an answer key rather than judged by
reading the code. The simulated processor records every discrepancy it
injects, and the tests and the 50M run compare the job's breaks against it.
Reading the first benchmark night's output also exposed a gap that the
tests had not covered: late settlements from before the first reconciled day
would have become false breaks. That led to the cutover rule; the 311/311
result is from the run after it.
