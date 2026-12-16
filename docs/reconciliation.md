# Nightly reconciliation (M6)

The ledger can be internally perfect and still be wrong about the world. A
top-up the processor never actually collected, a payout it sent twice, a
chargeback nobody booked: none of these break a ledger invariant. They are
found by comparing the ledger with the processor's own record, every day.
That comparison is what this milestone builds.

## What is compared

The **ledger side** is every entry on a `processor_clearing` account, i.e.
all money that went through the processor:

- a top-up is booked as wallet +A, clearing −A;
- a payout as driver −A, clearing +A.

The **processor side** is its daily settlement file (CSV):

```
processor_txn_id,merchant_reference,type,amount,currency,event_date,settlement_date
pt_9c1f…,topup-7781,CHARGE,1500,USD,2026-12-14,2026-12-15
```

`merchant_reference` is the idempotency key we sent with the request, so
both sides share a key. Rows are matched on that key and on the amount the
row implies for the clearing account:

- a CHARGE of A matches −A;
- a PAYOUT matches +A;
- a CHARGEBACK of A matches a ledger reversal of +A, booked with key
  `chargeback:<processor_txn_id>`.

## How it works

`reconcile -date D` ([cmd/reconcile](../cmd/reconcile), package
[internal/recon](../internal/recon)), in one transaction:

1. **Load** day D's ledger movements and settlement rows into `recon_items`
   (migration 0005), one row per movement per side.
   - Loading is idempotent: `UNIQUE (side, source_id)`.
   - A malformed file is rejected whole. Half a file would surface two days
     later as hundreds of false `missing_in_processor` breaks.
2. **Match** every item that is still unmatched, from any day, against
   everything sharing its key ([match.go](../internal/recon/match.go)):

| Situation | Outcome | When |
|---|---|---|
| same key, same amount | matched | immediately (a break that matches later is *closed*) |
| same key, different amount | `amount_mismatch` (both sides, linked) | immediately |
| another row for a key that already matched | `duplicate_in_processor` | immediately |
| a chargeback with no booked reversal | `unbooked_chargeback` | immediately |
| a ledger movement with no row | `missing_in_processor` | after `-grace` days (default 2) |
| a row with no ledger movement | `missing_in_ledger` | after `-grace` days |

   The grace period is there because settlement is often a day late; such
   an item just waits as *pending*. A break stays open, and is reported as
   *stale* after 7 days, until a later run matches it. The fix is a
   correcting ledger entry with the right key, never an edit to these tables.
3. **Report** (written to `out/recon/reports/recon-<date>.md`):
   - counts and net amounts per state and break type;
   - new, stale and resolved breaks;
   - drift, and ledger integrity checks.
4. **File an issue** if anything needs a person: new or stale breaks, a load
   gap, or a failed integrity check.
   - It goes to GitHub with `GITHUB_REPO`/`GITHUB_TOKEN` set
     ([filer.go](../internal/recon/filer.go)); otherwise to a Markdown file.
   - An issue is filed at most once per date. The run claims the date before
     calling the filer, so re-runs and concurrent runs don't file twice.
   - Exit status 3 tells the scheduler an issue was filed.

### Drift

Drift is the clearing account per the ledger, minus the same per the
processor, summed over every reconciled day. Matched pairs cancel, so drift
always equals *pending* (timing, which should clear) plus *breaks*. The
report shows that split.

The independent check is the **load gap**: the ledger total recomputed
straight from `entries`, minus what was loaded into `recon_items`. It must be
0. It is non-zero if a day in the window was never reconciled, or if loading
dropped a movement. A bug there would otherwise look like a clean day.

### Ledger integrity

The same run re-checks the ledger's own invariants, independently of the
triggers that enforce them at write time:

- no unbalanced transaction posted that day;
- all entries sum to 0;
- 20 random balance checkpoints equal a fresh sum of their entries.

### Cutover

The first file contains late settlements for days that were never
reconciled. Rows whose `event_date` is before the first reconciled day are
skipped and counted (`pre_cutover_rows`: 294 on the benchmark's first day).
Otherwise they would all become false `missing_in_ledger` breaks two days
later. Reading the first benchmark run's output showed this.

## Simulated processor

[internal/recon/procsim](../internal/recon/procsim) and `processor-sim`
write the settlement file from the ledger's movements. Discrepancies are
injected at configured rates, and an answer key lists them (`.truth.json`):

- never settled;
- wrong amount;
- settled twice;
- a day late (should *not* become a break);
- charged back;
- unknown rows.

Every decision is a hash of the seed and the merchant reference, so any
day's file is the same however the files are generated. That is what lets
the tests require the job to find **exactly** the injected set.

## Evidence

| Test | Claim |
|---|---|
| `TestMatchCases` | one case per rule, including late settlement, closing a break, sign errors, and chargebacks booked or not |
| `TestMatchFindsExactlyWhatWasInjected` | property test (rapid): random days, rates and grace; the breaks found equal the answer key, and no late settlement becomes a break. With the "already paired → duplicate" rule removed, it fails on its first case. |
| `TestJobAcrossDays` | the real job on a fresh database. 400 real top-ups and payouts and four days of simulated files round-tripped through CSV must give: breaks equal to the answer key, load gap 0, drift = pending + breaks, a re-run that changes nothing and files nothing, and a booked chargeback reversal that closes its break |
| `TestReadFeedRejectsBadFiles` | bad header, negative amount, unknown type, wrong settlement date, repeated transaction ID, short row |
| `TestGitHubFiler` | request shape against a fake GitHub; a 401 is an error, not a filed issue |

**At 50M entries** (`make recon-bench`: the benchmark database, six
consecutive days, default rates):

- about 15,200 processor movements a day;
- about 370 injected discrepancies a day, mostly late settlements.

Results:

- The job found **311 breaks, exactly the injected set**: none missed, none
  extra.
- Each night takes ~2.8–3.3 s end to end, including container start. The first night took 9 s,
  including the migration and a cold cache.
- Within that, the ledger query takes ~0.4 s (BRIN on `entries.created_at`)
  and `books_sum_to_zero` ~1 s (a full scan of 50M rows). The rest is
  loading and matching.

`make recon-bench` reproduces this run; reports and filed issues go to
`out/recon-bench/`.

## Scheduling

The job reconciles a day only once it is over, and needs that day's file.
Run it after the processor's file lands, e.g. at 06:00 UTC:

```yaml
apiVersion: batch/v1
kind: CronJob
metadata: {name: ledger-reconcile}
spec:
  schedule: "0 6 * * *"
  concurrencyPolicy: Forbid      # the job also takes an advisory lock
  jobTemplate:
    spec:
      backoffLimit: 3            # re-running a date is safe
      template:
        spec:
          restartPolicy: Never
          containers:
            - name: reconcile
              image: fareledger:latest
              args: ["reconcile", "-feeds", "/feeds", "-reports", "/reports"]
              envFrom: [{secretRef: {name: ledger-db}}, {secretRef: {name: recon-github}}]
```

Exit status 0 means a clean day, 3 that an issue was filed, 1 that the run
failed (e.g. the file is missing). A missing file is a failure, not an empty
day.

## Not covered

- **Fees and FX.** A real file deducts processor fees and may settle in
  another currency. Both would be booked as their own ledger lines and
  matched the same way.
- **Partial captures and split settlements** (one ledger movement, several
  rows). The matcher pairs one-to-one; many-to-one would need amount
  grouping per key.
- **Card refunds.** Refunds currently go to the wallet (M3), so they never
  reach the processor.
- **A UI for working breaks.** They are closed by booking corrections; there
  is no "accept and close" with an audit note yet.
