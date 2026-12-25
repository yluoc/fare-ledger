# Nightly reconciliation (M6)

Reconciliation means comparing our records with someone else's records, and
finding where they differ.

The ledger can be fully correct inside and still be wrong about the real
world. Some examples:

- a top-up that the processor never actually collected;
- a payout that the processor sent twice;
- a chargeback (the card owner's bank took the money back) that nobody
  recorded in the ledger.

None of these break a ledger invariant (a rule that must always be true, such
as "every transaction adds up to 0"). We find them by comparing the ledger
with the processor's own records, every day. This milestone builds that
comparison.

## What is compared

The **ledger side** is every entry on a `processor_clearing` account. A
clearing account holds money that is moving between us and the processor. So
these entries are all the money that went through the processor:

- a top-up is booked as wallet +A, clearing −A;
- a payout is booked as driver −A, clearing +A.

The **processor side** is the processor's daily settlement file (CSV). A
settlement file is the processor's list of the money it actually moved that
day:

```
processor_txn_id,merchant_reference,type,amount,currency,event_date,settlement_date
pt_9c1f…,topup-7781,CHARGE,1500,USD,2026-12-14,2026-12-15
```

`merchant_reference` is the idempotency key we sent with the request. (An
idempotency key is a unique ID for a request. Sending the same request again
with the same key does not do it twice.) So both sides have the same key.

We match rows on that key, and on the amount the row means for the clearing
account:

- a CHARGE of A matches −A;
- a PAYOUT matches +A;
- a CHARGEBACK of A matches a ledger reversal of +A. That reversal is booked
  with key `chargeback:<processor_txn_id>`.

## How it works

`reconcile -date D` ([cmd/reconcile](../cmd/reconcile), package
[internal/recon](../internal/recon)) does these steps in one transaction:

1. **Load** day D's ledger movements and settlement rows into `recon_items`
   (migration 0005). There is one row per movement per side.
   - Loading is idempotent (running it twice gives the same result as running
     it once). This is enforced by `UNIQUE (side, source_id)`.
   - If the file is badly formed, the whole file is rejected. If we loaded
     only half a file, two days later it would show up as hundreds of false
     `missing_in_processor` breaks. (A break is a difference between the two
     sides. A false break is one that is not a real problem.)
2. **Match.** Take every item that is still unmatched, from any day. Compare
   it with everything that has the same key
   ([match.go](../internal/recon/match.go)):

| Situation | Outcome | When |
|---|---|---|
| same key, same amount | matched | immediately (a break that matches later is *closed*) |
| same key, different amount | `amount_mismatch` (both sides, linked) | immediately |
| another row for a key that already matched | `duplicate_in_processor` | immediately |
| a chargeback with no booked reversal | `unbooked_chargeback` | immediately |
| a ledger movement with no row | `missing_in_processor` | after `-grace` days (default 2) |
| a row with no ledger movement | `missing_in_ledger` | after `-grace` days |

   - The grace period is how long we wait before calling a missing item a
     break. We need it because settlement often comes a day late. During the
     grace period the item just waits as *pending*.
   - A break stays open until a later run matches it. After 7 days it is
     reported as *stale*.
   - To fix a break, book a correcting ledger entry with the right key. Never
     edit these tables directly.
3. **Report.** The report is written to `out/recon/reports/recon-<date>.md`.
   It shows:
   - counts and net amounts for each state and each break type;
   - new, stale and resolved breaks;
   - drift, and ledger integrity checks.
4. **File an issue** if a person needs to look at something. That means: new
   or stale breaks, a load gap, or a failed integrity check.
   - If `GITHUB_REPO`/`GITHUB_TOKEN` are set, the issue goes to GitHub
     ([filer.go](../internal/recon/filer.go)). If not, it goes to a Markdown
     file.
   - Only one issue is filed per date at most. The run claims the date before
     it calls the filer. So re-runs, and runs at the same time, don't file
     twice.
   - Exit status 3 tells the scheduler that an issue was filed.

### Drift

Drift is how far the two sides have moved apart in total:

- Take the clearing account balance according to the ledger.
- Subtract the clearing account balance according to the processor.
- Add this up over every reconciled day.

Matched pairs cancel each other out. So drift always equals *pending* plus
*breaks*. Pending is a timing difference, which should clear by itself. The
report shows this split.

The separate, independent check is the **load gap**:

- Recompute the ledger total directly from `entries`.
- Subtract what was loaded into `recon_items`.
- The result must be 0.

It is not 0 if a day in the window was never reconciled, or if loading lost a
movement. Without this check, a bug in loading would look like a clean day.

### Ledger integrity

The same run checks the ledger's own invariants again. It does this
separately from the triggers that enforce them when data is written:

- no unbalanced transaction was posted that day;
- all entries add up to 0;
- 20 random balance checkpoints equal a fresh sum of their entries. (A
  checkpoint is a saved balance up to a certain entry.)

### Cutover

Cutover is the first day we start reconciling.

- The first file has late settlements for days that were never reconciled.
- Rows whose `event_date` is before the first reconciled day are skipped and
  counted (`pre_cutover_rows`: 294 on the benchmark's first day).
- If we did not skip them, two days later they would all become false
  `missing_in_ledger` breaks.
- We found this by reading the output of the first benchmark run.

## Simulated processor

[internal/recon/procsim](../internal/recon/procsim) and `processor-sim`
create the settlement file from the ledger's movements. They add errors on
purpose, at set rates. An answer key lists every added error (`.truth.json`).
The kinds of errors:

- never settled;
- wrong amount;
- settled twice;
- a day late (this should *not* become a break);
- charged back;
- unknown rows.

Every choice is made from a hash of the seed and the merchant reference. So
the file for a given day is always the same, no matter how the files are
generated. Because of this, the tests can require the job to find
**exactly** the added set of errors.

## Evidence

| Test | Claim |
|---|---|
| `TestMatchCases` | one case per rule, including late settlement, closing a break, sign errors, and chargebacks booked or not |
| `TestMatchFindsExactlyWhatWasInjected` | property test (rapid): random days, rates and grace; the breaks found equal the answer key, and no late settlement becomes a break. With the "already paired → duplicate" rule removed, it fails on its first case. |
| `TestJobAcrossDays` | the real job on a fresh database. 400 real top-ups and payouts and four days of simulated files round-tripped through CSV must give: breaks equal to the answer key, load gap 0, drift = pending + breaks, a re-run that changes nothing and files nothing, and a booked chargeback reversal that closes its break |
| `TestReadFeedRejectsBadFiles` | bad header, negative amount, unknown type, wrong settlement date, repeated transaction ID, short row |
| `TestGitHubFiler` | request shape against a fake GitHub; a 401 is an error, not a filed issue |

(A property test runs the code on many random inputs and checks that a rule
is always true.)

**At 50M entries** (`make recon-bench`: the benchmark database, six days in
a row, default rates):

- about 15,200 processor movements a day;
- about 370 added errors a day, mostly late settlements.

Results:

- The job found **311 breaks, exactly the injected set**. It missed none and
  found none extra.
- Each night takes about 2.8–3.3 s from start to finish, including starting
  the container. The first night took 9 s. That includes the migration and a
  cold cache (data not yet in memory).
- Inside that time:
  - the ledger query takes about 0.4 s (it uses the BRIN index on
    `entries.created_at`; BRIN is a very small index for data stored in time
    order);
  - `books_sum_to_zero` takes about 1 s (it reads all 50M rows);
  - the rest is loading and matching.

`make recon-bench` repeats this run. Reports and filed issues go to
`out/recon-bench/`.

## Scheduling

The job reconciles a day only after that day is over. It also needs that
day's file. So run it after the processor's file arrives, for example at
06:00 UTC:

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

Exit status:

- 0 means a clean day.
- 3 means an issue was filed.
- 1 means the run failed (for example, the file is missing).

A missing file is a failure. It is not treated as a day with no activity.

## Not covered

- **Fees and FX (currency exchange).** A real file takes off processor fees.
  It may also settle in another currency. Both would be booked as their own
  ledger lines, and matched the same way.
- **Partial captures and split settlements** (one ledger movement, several
  rows). The matcher pairs one row with one row. Matching many rows to one
  would need us to group amounts by key.
- **Card refunds.** Right now refunds go to the wallet (M3). So they never
  reach the processor.
- **A UI for handling breaks.** Breaks are closed by booking corrections.
  There is no "accept and close" button with an audit note yet.
