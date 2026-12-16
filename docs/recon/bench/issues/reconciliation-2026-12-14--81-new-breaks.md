# Reconciliation 2026-12-14: 81 new breaks

Labels: reconciliation

# Reconciliation report, 2026-12-14

Loaded 15217 ledger movements and 15239 settlement rows (0 skipped as before the first reconciled day); 30451 items changed state.

| | Items | Net amount |
|---|---:|---:|
| matched | 151330 | 0.00 |
| pending (within grace) | 385 | -20396.40 |
| break: missing_in_processor | 28 | -2036.32 |
| break: missing_in_ledger | 30 | 1455.47 |
| break: amount_mismatch | 132 | -25.53 |
| break: duplicate_in_processor | 94 | 7205.49 |
| break: unbooked_chargeback | 34 | -3803.00 |

**Drift since 2026-12-10:** ledger -5138444.57, processor -5120844.28, drift -17600.29 = -20396.40 pending + 2796.11 in breaks. Load gap: 0.00.

Resolved today: 0. New breaks: 81. Stale breaks: 0.

## New breaks

| id | type | side | reference | amount | since |
|---:|---|---|---|---:|---|
| 31025 | missing_in_processor | ledger | `seed:18267441` | -160.96 USD | 2026-12-14 |
| 31294 | missing_in_processor | ledger | `seed:18268340` | 221.25 USD | 2026-12-14 |
| 32865 | missing_in_processor | ledger | `seed:18273565` | -121.52 USD | 2026-12-14 |
| 34987 | missing_in_processor | ledger | `seed:18280643` | -103.12 USD | 2026-12-14 |
| 35032 | missing_in_processor | ledger | `seed:18280800` | 104.70 USD | 2026-12-14 |
| 37646 | missing_in_processor | ledger | `seed:18289504` | -146.56 USD | 2026-12-14 |
| 38141 | missing_in_processor | ledger | `seed:18291161` | -157.40 USD | 2026-12-14 |
| 40059 | missing_in_processor | ledger | `seed:18297545` | -133.68 USD | 2026-12-14 |
| 40463 | missing_in_processor | ledger | `seed:18298901` | -65.92 USD | 2026-12-14 |
| 40552 | missing_in_processor | ledger | `seed:18299200` | 78.10 USD | 2026-12-14 |
| 40867 | missing_in_processor | ledger | `seed:18300243` | -154.00 USD | 2026-12-14 |
| 41565 | missing_in_processor | ledger | `seed:18302565` | -185.80 USD | 2026-12-14 |
| 42236 | missing_in_processor | ledger | `seed:18304804` | -95.64 USD | 2026-12-14 |
| 42977 | missing_in_processor | ledger | `seed:18307281` | -32.16 USD | 2026-12-14 |
| 44767 | missing_in_processor | ledger | `seed:18313243` | -80.48 USD | 2026-12-14 |
| 44814 | missing_in_processor | ledger | `seed:18313402` | -121.92 USD | 2026-12-14 |
| 60601 | missing_in_ledger | processor | `ext-2026-12-11-0` | -10.26 USD | 2026-12-14 |
| 60602 | missing_in_ledger | processor | `ext-2026-12-11-1` | -92.37 USD | 2026-12-14 |
| 60603 | missing_in_ledger | processor | `ext-2026-12-11-2` | -46.04 USD | 2026-12-14 |
| 60604 | missing_in_ledger | processor | `ext-2026-12-11-3` | -28.15 USD | 2026-12-14 |
| 60605 | missing_in_ledger | processor | `ext-2026-12-11-4` | -38.70 USD | 2026-12-14 |
| 60606 | missing_in_ledger | processor | `ext-2026-12-11-5` | -20.81 USD | 2026-12-14 |
| 60607 | missing_in_ledger | processor | `ext-2026-12-11-6` | -74.48 USD | 2026-12-14 |
| 60608 | missing_in_ledger | processor | `ext-2026-12-11-7` | -56.59 USD | 2026-12-14 |
| 60609 | missing_in_ledger | processor | `ext-2026-12-11-8` | -53.38 USD | 2026-12-14 |
| 60610 | missing_in_ledger | processor | `ext-2026-12-11-9` | -35.49 USD | 2026-12-14 |
| 60611 | missing_in_ledger | processor | `ext-2026-12-11-10` | -79.43 USD | 2026-12-14 |
| 60612 | missing_in_ledger | processor | `ext-2026-12-11-11` | -97.32 USD | 2026-12-14 |
| 60613 | missing_in_ledger | processor | `ext-2026-12-11-12` | -43.65 USD | 2026-12-14 |
| 60614 | missing_in_ledger | processor | `ext-2026-12-11-13` | -61.54 USD | 2026-12-14 |
| 60615 | missing_in_ledger | processor | `ext-2026-12-11-14` | -7.87 USD | 2026-12-14 |
| 121779 | amount_mismatch | ledger | `seed:18417482` | -77.80 USD | 2026-12-14 |
| 125375 | amount_mismatch | ledger | `seed:18429464` | -112.76 USD | 2026-12-14 |
| 125793 | amount_mismatch | ledger | `seed:18430862` | -63.88 USD | 2026-12-14 |
| 127137 | amount_mismatch | ledger | `seed:18435342` | -141.24 USD | 2026-12-14 |
| 129863 | amount_mismatch | ledger | `seed:18444424` | -184.48 USD | 2026-12-14 |
| 129899 | amount_mismatch | ledger | `seed:18444544` | -61.36 USD | 2026-12-14 |
| 132075 | amount_mismatch | ledger | `seed:18451802` | -109.56 USD | 2026-12-14 |
| 132710 | amount_mismatch | ledger | `seed:18453921` | -130.44 USD | 2026-12-14 |
| 132765 | amount_mismatch | ledger | `seed:18454102` | -108.16 USD | 2026-12-14 |
| 135796 | amount_mismatch | ledger | `seed:18464203` | -95.84 USD | 2026-12-14 |
| 135867 | amount_mismatch | ledger | `seed:18464442` | -57.88 USD | 2026-12-14 |
| 137287 | amount_mismatch | processor | `seed:18417482` | -75.91 USD | 2026-12-14 |
| 137606 | duplicate_in_processor | processor | `seed:18418564` | -138.12 USD | 2026-12-14 |
| 137792 | duplicate_in_processor | processor | `seed:18419200` | 47.40 USD | 2026-12-14 |
| 138223 | duplicate_in_processor | processor | `seed:18420665` | -127.44 USD | 2026-12-14 |
| 139263 | duplicate_in_processor | processor | `seed:18424222` | -163.68 USD | 2026-12-14 |
| 139516 | duplicate_in_processor | processor | `seed:18425083` | -83.88 USD | 2026-12-14 |
| 139844 | duplicate_in_processor | processor | `seed:18426200` | 187.50 USD | 2026-12-14 |
| 140597 | duplicate_in_processor | processor | `seed:18428745` | -184.88 USD | 2026-12-14 |
| 140747 | duplicate_in_processor | processor | `seed:18429261` | -161.64 USD | 2026-12-14 |
| 140810 | amount_mismatch | processor | `seed:18429464` | -116.84 USD | 2026-12-14 |
| 141214 | amount_mismatch | processor | `seed:18430862` | -66.28 USD | 2026-12-14 |
| 141636 | duplicate_in_processor | processor | `seed:18432301` | -94.48 USD | 2026-12-14 |
| 141955 | duplicate_in_processor | processor | `seed:18433382` | -121.52 USD | 2026-12-14 |
| 142052 | unbooked_chargeback | processor | `chargeback:pt_3f6bcbe936bc4719` | 38.96 USD | 2026-12-14 |
| 142157 | duplicate_in_processor | processor | `seed:18434064` | -70.52 USD | 2026-12-14 |
| 142392 | duplicate_in_processor | processor | `seed:18434861` | -170.36 USD | 2026-12-14 |
| 142535 | amount_mismatch | processor | `seed:18435342` | -141.90 USD | 2026-12-14 |
| 142932 | unbooked_chargeback | processor | `chargeback:pt_9006b8bfc760d039` | 105.72 USD | 2026-12-14 |
| 144014 | duplicate_in_processor | processor | `seed:18440382` | -167.60 USD | 2026-12-14 |
| 144268 | unbooked_chargeback | processor | `chargeback:pt_8f80767e54ad307d` | 95.84 USD | 2026-12-14 |
| 144544 | duplicate_in_processor | processor | `seed:18442185` | -47.40 USD | 2026-12-14 |
| 144844 | unbooked_chargeback | processor | `chargeback:pt_553f9f6d1abeca68` | 67.84 USD | 2026-12-14 |
| 145003 | unbooked_chargeback | processor | `chargeback:pt_42fec96d1024b6a8` | 185.36 USD | 2026-12-14 |
| 145068 | duplicate_in_processor | processor | `seed:18443940` | 230.15 USD | 2026-12-14 |
| 145211 | amount_mismatch | processor | `seed:18444424` | -181.31 USD | 2026-12-14 |
| 145247 | amount_mismatch | processor | `seed:18444544` | -65.78 USD | 2026-12-14 |
| 145808 | duplicate_in_processor | processor | `seed:18446463` | -58.32 USD | 2026-12-14 |
| 146202 | duplicate_in_processor | processor | `seed:18447802` | -88.24 USD | 2026-12-14 |
| 146605 | duplicate_in_processor | processor | `seed:18449162` | -98.96 USD | 2026-12-14 |
| 147382 | amount_mismatch | processor | `seed:18451802` | -105.13 USD | 2026-12-14 |
| 147843 | duplicate_in_processor | processor | `seed:18453363` | -73.64 USD | 2026-12-14 |
| 148008 | amount_mismatch | processor | `seed:18453921` | -127.95 USD | 2026-12-14 |
| 148063 | amount_mismatch | processor | `seed:18454102` | -107.23 USD | 2026-12-14 |
| 148794 | unbooked_chargeback | processor | `chargeback:pt_da426340b5096db2` | 126.80 USD | 2026-12-14 |
| 149306 | duplicate_in_processor | processor | `seed:18458305` | -182.44 USD | 2026-12-14 |
| 149445 | unbooked_chargeback | processor | `chargeback:pt_2b600b941cf2be80` | 187.84 USD | 2026-12-14 |
| 149642 | duplicate_in_processor | processor | `seed:18459445` | -133.36 USD | 2026-12-14 |
| 151041 | amount_mismatch | processor | `seed:18464203` | -99.56 USD | 2026-12-14 |
| 151110 | amount_mismatch | processor | `seed:18464442` | -54.93 USD | 2026-12-14 |

## Ledger integrity

- ok day_transactions_balanced: 0 unbalanced transactions posted that day (45 ms)
- ok books_sum_to_zero: all entries sum to 0 (995 ms)
- ok checkpoints_match_entries: 0 of 20 sampled checkpoints disagree with their entries (322 ms)
