# Reconciliation 2026-12-10: 52 new breaks

Labels: reconciliation

# Reconciliation report, 2026-12-10

Loaded 15217 ledger movements and 15248 settlement rows (294 skipped as before the first reconciled day); 29850 items changed state.

| | Items | Net amount |
|---|---:|---:|
| matched | 29798 | 0.00 |
| pending (within grace) | 321 | -21811.94 |
| break: amount_mismatch | 24 | -19.34 |
| break: duplicate_in_processor | 19 | 1195.76 |
| break: unbooked_chargeback | 9 | -1021.16 |

**Drift since 2026-12-10:** ledger -1035132.74, processor -1013476.06, drift -21656.68 = -21811.94 pending + 155.26 in breaks. Load gap: 0.00.

Resolved today: 0. New breaks: 52. Stale breaks: 0.

## New breaks

| id | type | side | reference | amount | since |
|---:|---|---|---|---:|---|
| 2640 | amount_mismatch | ledger | `seed:18222664` | -118.44 USD | 2026-12-10 |
| 4750 | amount_mismatch | ledger | `seed:18229702` | -70.28 USD | 2026-12-10 |
| 4823 | amount_mismatch | ledger | `seed:18229943` | -134.36 USD | 2026-12-10 |
| 5795 | amount_mismatch | ledger | `seed:18233183` | -35.80 USD | 2026-12-10 |
| 6101 | amount_mismatch | ledger | `seed:18234203` | -64.08 USD | 2026-12-10 |
| 7280 | amount_mismatch | ledger | `seed:18238140` | 134.65 USD | 2026-12-10 |
| 9590 | amount_mismatch | ledger | `seed:18245840` | 197.20 USD | 2026-12-10 |
| 11564 | amount_mismatch | ledger | `seed:18252420` | 44.10 USD | 2026-12-10 |
| 12340 | amount_mismatch | ledger | `seed:18255002` | -128.80 USD | 2026-12-10 |
| 12710 | amount_mismatch | ledger | `seed:18256240` | 73.30 USD | 2026-12-10 |
| 13209 | amount_mismatch | ledger | `seed:18257901` | -142.96 USD | 2026-12-10 |
| 14205 | amount_mismatch | ledger | `seed:18261221` | -65.92 USD | 2026-12-10 |
| 15287 | unbooked_chargeback | processor | `chargeback:pt_44aec7ccce83b3c0` | 69.76 USD | 2026-12-10 |
| 15386 | unbooked_chargeback | processor | `chargeback:pt_5fff51ccde5cda38` | 88.00 USD | 2026-12-10 |
| 16033 | unbooked_chargeback | processor | `chargeback:pt_165b77bd4e6fc7aa` | 92.96 USD | 2026-12-10 |
| 16431 | unbooked_chargeback | processor | `chargeback:pt_191bcec66d7cab82` | 173.48 USD | 2026-12-10 |
| 16565 | duplicate_in_processor | processor | `seed:18218405` | -108.88 USD | 2026-12-10 |
| 16820 | duplicate_in_processor | processor | `seed:18219281` | -92.16 USD | 2026-12-10 |
| 17818 | amount_mismatch | processor | `seed:18222664` | -117.75 USD | 2026-12-10 |
| 18272 | duplicate_in_processor | processor | `seed:18224205` | -53.92 USD | 2026-12-10 |
| 18692 | duplicate_in_processor | processor | `seed:18225642` | -180.28 USD | 2026-12-10 |
| 19145 | unbooked_chargeback | processor | `chargeback:pt_99d4f63dae5a14cf` | 111.20 USD | 2026-12-10 |
| 19284 | duplicate_in_processor | processor | `seed:18227645` | -91.12 USD | 2026-12-10 |
| 19352 | duplicate_in_processor | processor | `seed:18227880` | 187.30 USD | 2026-12-10 |
| 19449 | unbooked_chargeback | processor | `chargeback:pt_c13ecfb8e83c169f` | 129.56 USD | 2026-12-10 |
| 19591 | duplicate_in_processor | processor | `seed:18228683` | -33.00 USD | 2026-12-10 |
| 19894 | amount_mismatch | processor | `seed:18229702` | -67.95 USD | 2026-12-10 |
| 19965 | amount_mismatch | processor | `seed:18229943` | -139.02 USD | 2026-12-10 |
| 20435 | duplicate_in_processor | processor | `seed:18231541` | -139.36 USD | 2026-12-10 |
| 20741 | duplicate_in_processor | processor | `seed:18232581` | -109.20 USD | 2026-12-10 |
| 20918 | amount_mismatch | processor | `seed:18233183` | -35.31 USD | 2026-12-10 |
| 21192 | duplicate_in_processor | processor | `seed:18234105` | -67.92 USD | 2026-12-10 |
| 21219 | amount_mismatch | processor | `seed:18234203` | -60.97 USD | 2026-12-10 |
| 22369 | amount_mismatch | processor | `seed:18238140` | 132.38 USD | 2026-12-10 |
| 22484 | duplicate_in_processor | processor | `seed:18238523` | -85.00 USD | 2026-12-10 |
| 22906 | duplicate_in_processor | processor | `seed:18239944` | -161.76 USD | 2026-12-10 |
| 23052 | duplicate_in_processor | processor | `seed:18240440` | 37.85 USD | 2026-12-10 |
| 24641 | amount_mismatch | processor | `seed:18245840` | 200.22 USD | 2026-12-10 |
| 25078 | duplicate_in_processor | processor | `seed:18247325` | -115.04 USD | 2026-12-10 |
| 25106 | unbooked_chargeback | processor | `chargeback:pt_03205761bcedb03c` | 164.92 USD | 2026-12-10 |
| 25618 | unbooked_chargeback | processor | `chargeback:pt_ff3bd971210f9828` | 92.72 USD | 2026-12-10 |
| 25924 | duplicate_in_processor | processor | `seed:18250182` | -46.92 USD | 2026-12-10 |
| 26580 | amount_mismatch | processor | `seed:18252420` | 46.06 USD | 2026-12-10 |
| 27338 | amount_mismatch | processor | `seed:18255002` | -124.83 USD | 2026-12-10 |
| 27627 | duplicate_in_processor | processor | `seed:18255981` | -83.48 USD | 2026-12-10 |
| 27702 | amount_mismatch | processor | `seed:18256240` | 75.70 USD | 2026-12-10 |
| 28034 | unbooked_chargeback | processor | `chargeback:pt_655d08e322a0c6b8` | 98.56 USD | 2026-12-10 |
| 28095 | duplicate_in_processor | processor | `seed:18257563` | -31.96 USD | 2026-12-10 |
| 28193 | amount_mismatch | processor | `seed:18257901` | -138.75 USD | 2026-12-10 |
| 29162 | amount_mismatch | processor | `seed:18261221` | -61.83 USD | 2026-12-10 |
| 29601 | duplicate_in_processor | processor | `seed:18262720` | 76.05 USD | 2026-12-10 |
| 29667 | duplicate_in_processor | processor | `seed:18262925` | -96.96 USD | 2026-12-10 |

## Ledger integrity

- ok day_transactions_balanced: 0 unbalanced transactions posted that day (37 ms)
- ok books_sum_to_zero: all entries sum to 0 (3815 ms)
- ok checkpoints_match_entries: 0 of 20 sampled checkpoints disagree with their entries (3523 ms)
