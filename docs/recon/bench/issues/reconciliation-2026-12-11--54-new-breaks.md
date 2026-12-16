# Reconciliation 2026-12-11: 54 new breaks

Labels: reconciliation

# Reconciliation report, 2026-12-11

Loaded 15222 ledger movements and 15222 settlement rows (0 skipped as before the first reconciled day); 30390 items changed state.

| | Items | Net amount |
|---|---:|---:|
| matched | 60134 | 0.00 |
| pending (within grace) | 375 | -21889.35 |
| break: amount_mismatch | 54 | -27.76 |
| break: duplicate_in_processor | 38 | 2313.93 |
| break: unbooked_chargeback | 14 | -1732.24 |

**Drift since 2026-12-10:** ledger -2069295.83, processor -2047960.41, drift -21335.42 = -21889.35 pending + 553.93 in breaks. Load gap: 0.00.

Resolved today: 0. New breaks: 54. Stale breaks: 0.

## New breaks

| id | type | side | reference | amount | since |
|---:|---|---|---|---:|---|
| 30849 | amount_mismatch | ledger | `seed:18266845` | -144.52 USD | 2026-12-11 |
| 33514 | amount_mismatch | ledger | `seed:18275740` | 189.30 USD | 2026-12-11 |
| 34126 | amount_mismatch | ledger | `seed:18277780` | 83.55 USD | 2026-12-11 |
| 34599 | amount_mismatch | ledger | `seed:18279345` | -121.68 USD | 2026-12-11 |
| 37224 | amount_mismatch | ledger | `seed:18288102` | -34.20 USD | 2026-12-11 |
| 38670 | amount_mismatch | ledger | `seed:18292922` | -116.60 USD | 2026-12-11 |
| 39534 | amount_mismatch | ledger | `seed:18295802` | -68.96 USD | 2026-12-11 |
| 40846 | amount_mismatch | ledger | `seed:18300180` | 158.70 USD | 2026-12-11 |
| 41476 | amount_mismatch | ledger | `seed:18302280` | 215.95 USD | 2026-12-11 |
| 41723 | amount_mismatch | ledger | `seed:18303101` | -100.96 USD | 2026-12-11 |
| 42485 | amount_mismatch | ledger | `seed:18305641` | -121.44 USD | 2026-12-11 |
| 43246 | amount_mismatch | ledger | `seed:18308180` | 58.90 USD | 2026-12-11 |
| 43707 | amount_mismatch | ledger | `seed:18309705` | -127.68 USD | 2026-12-11 |
| 44135 | amount_mismatch | ledger | `seed:18311141` | -164.40 USD | 2026-12-11 |
| 44297 | amount_mismatch | ledger | `seed:18311681` | -56.80 USD | 2026-12-11 |
| 46354 | amount_mismatch | processor | `seed:18266845` | -145.84 USD | 2026-12-11 |
| 46415 | duplicate_in_processor | processor | `seed:18267061` | -96.32 USD | 2026-12-11 |
| 47694 | duplicate_in_processor | processor | `seed:18271422` | -113.36 USD | 2026-12-11 |
| 47843 | duplicate_in_processor | processor | `seed:18271924` | -144.68 USD | 2026-12-11 |
| 47932 | duplicate_in_processor | processor | `seed:18272224` | -146.48 USD | 2026-12-11 |
| 48695 | duplicate_in_processor | processor | `seed:18274824` | -110.44 USD | 2026-12-11 |
| 48959 | amount_mismatch | processor | `seed:18275740` | 192.04 USD | 2026-12-11 |
| 49259 | unbooked_chargeback | processor | `chargeback:pt_8a6eddd5a575e270` | 169.24 USD | 2026-12-11 |
| 49312 | duplicate_in_processor | processor | `seed:18276941` | -108.16 USD | 2026-12-11 |
| 49561 | amount_mismatch | processor | `seed:18277780` | 88.27 USD | 2026-12-11 |
| 49568 | duplicate_in_processor | processor | `seed:18277800` | 157.40 USD | 2026-12-11 |
| 49648 | duplicate_in_processor | processor | `seed:18278064` | -132.48 USD | 2026-12-11 |
| 49706 | unbooked_chargeback | processor | `chargeback:pt_c1a38060e941a5a9` | 175.64 USD | 2026-12-11 |
| 50025 | amount_mismatch | processor | `seed:18279345` | -116.89 USD | 2026-12-11 |
| 50149 | duplicate_in_processor | processor | `seed:18279765` | -100.20 USD | 2026-12-11 |
| 50205 | duplicate_in_processor | processor | `seed:18279960` | 100.55 USD | 2026-12-11 |
| 51009 | duplicate_in_processor | processor | `seed:18282703` | -174.28 USD | 2026-12-11 |
| 51523 | duplicate_in_processor | processor | `seed:18284460` | 104.45 USD | 2026-12-11 |
| 51712 | duplicate_in_processor | processor | `seed:18285100` | 164.05 USD | 2026-12-11 |
| 52492 | unbooked_chargeback | processor | `chargeback:pt_56cbb97e75ea9922` | 91.04 USD | 2026-12-11 |
| 52594 | amount_mismatch | processor | `seed:18288102` | -39.02 USD | 2026-12-11 |
| 52888 | unbooked_chargeback | processor | `chargeback:pt_ca819bd1f1682bca` | 170.68 USD | 2026-12-11 |
| 53999 | amount_mismatch | processor | `seed:18292922` | -115.29 USD | 2026-12-11 |
| 54048 | duplicate_in_processor | processor | `seed:18293083` | -122.48 USD | 2026-12-11 |
| 54666 | duplicate_in_processor | processor | `seed:18295181` | -159.00 USD | 2026-12-11 |
| 54851 | amount_mismatch | processor | `seed:18295802` | -66.43 USD | 2026-12-11 |
| 56139 | amount_mismatch | processor | `seed:18300180` | 158.23 USD | 2026-12-11 |
| 56758 | amount_mismatch | processor | `seed:18302280` | 219.25 USD | 2026-12-11 |
| 57002 | amount_mismatch | processor | `seed:18303101` | -99.73 USD | 2026-12-11 |
| 57127 | duplicate_in_processor | processor | `seed:18303522` | -186.72 USD | 2026-12-11 |
| 57625 | duplicate_in_processor | processor | `seed:18305220` | 159.30 USD | 2026-12-11 |
| 57749 | amount_mismatch | processor | `seed:18305641` | -124.54 USD | 2026-12-11 |
| 58053 | duplicate_in_processor | processor | `seed:18306663` | -127.56 USD | 2026-12-11 |
| 58494 | amount_mismatch | processor | `seed:18308180` | 56.39 USD | 2026-12-11 |
| 58946 | amount_mismatch | processor | `seed:18309705` | -126.65 USD | 2026-12-11 |
| 59366 | amount_mismatch | processor | `seed:18311141` | -167.80 USD | 2026-12-11 |
| 59526 | amount_mismatch | processor | `seed:18311681` | -54.41 USD | 2026-12-11 |
| 59655 | duplicate_in_processor | processor | `seed:18312105` | -81.76 USD | 2026-12-11 |
| 60196 | unbooked_chargeback | processor | `chargeback:pt_7042387b76a1d8ae` | 104.48 USD | 2026-12-11 |

## Ledger integrity

- ok day_transactions_balanced: 0 unbalanced transactions posted that day (39 ms)
- ok books_sum_to_zero: all entries sum to 0 (1162 ms)
- ok checkpoints_match_entries: 0 of 20 sampled checkpoints disagree with their entries (31 ms)
