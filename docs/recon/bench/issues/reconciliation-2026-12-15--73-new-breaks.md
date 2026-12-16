# Reconciliation 2026-12-15: 73 new breaks

Labels: reconciliation

# Reconciliation report, 2026-12-15

Loaded 15222 ledger movements and 15228 settlement rows (0 skipped as before the first reconciled day); 30437 items changed state.

| | Items | Net amount |
|---|---:|---:|
| matched | 181694 | 0.00 |
| pending (within grace) | 398 | -20359.07 |
| break: missing_in_processor | 41 | -2924.33 |
| break: missing_in_ledger | 45 | 2251.32 |
| break: amount_mismatch | 160 | -12.67 |
| break: duplicate_in_processor | 106 | 8007.25 |
| break: unbooked_chargeback | 39 | -4440.72 |

**Drift since 2026-12-10:** ledger -6159950.90, processor -6142472.68, drift -17478.22 = -20359.07 pending + 2880.85 in breaks. Load gap: 0.00.

Resolved today: 0. New breaks: 73. Stale breaks: 0.

## New breaks

| id | type | side | reference | amount | since |
|---:|---|---|---|---:|---|
| 63447 | missing_in_processor | ledger | `seed:18324765` | -155.32 USD | 2026-12-15 |
| 64432 | missing_in_processor | ledger | `seed:18328060` | 66.65 USD | 2026-12-15 |
| 65061 | missing_in_processor | ledger | `seed:18330145` | -142.12 USD | 2026-12-15 |
| 66273 | missing_in_processor | ledger | `seed:18334185` | -82.16 USD | 2026-12-15 |
| 68677 | missing_in_processor | ledger | `seed:18342203` | -43.80 USD | 2026-12-15 |
| 69232 | missing_in_processor | ledger | `seed:18344060` | 146.10 USD | 2026-12-15 |
| 69806 | missing_in_processor | ledger | `seed:18345964` | -73.28 USD | 2026-12-15 |
| 71468 | missing_in_processor | ledger | `seed:18351504` | -185.64 USD | 2026-12-15 |
| 72474 | missing_in_processor | ledger | `seed:18354862` | -29.04 USD | 2026-12-15 |
| 72956 | missing_in_processor | ledger | `seed:18356464` | -108.64 USD | 2026-12-15 |
| 73363 | missing_in_processor | ledger | `seed:18357823` | -83.16 USD | 2026-12-15 |
| 74613 | missing_in_processor | ledger | `seed:18361985` | -116.32 USD | 2026-12-15 |
| 74946 | missing_in_processor | ledger | `seed:18363102` | -81.28 USD | 2026-12-15 |
| 91052 | missing_in_ledger | processor | `ext-2026-12-12-0` | -86.31 USD | 2026-12-15 |
| 91053 | missing_in_ledger | processor | `ext-2026-12-12-1` | -4.20 USD | 2026-12-15 |
| 91054 | missing_in_ledger | processor | `ext-2026-12-12-2` | -50.53 USD | 2026-12-15 |
| 91055 | missing_in_ledger | processor | `ext-2026-12-12-3` | -68.42 USD | 2026-12-15 |
| 91056 | missing_in_ledger | processor | `ext-2026-12-12-4` | -14.75 USD | 2026-12-15 |
| 91057 | missing_in_ledger | processor | `ext-2026-12-12-5` | -32.64 USD | 2026-12-15 |
| 91058 | missing_in_ledger | processor | `ext-2026-12-12-6` | -78.97 USD | 2026-12-15 |
| 91059 | missing_in_ledger | processor | `ext-2026-12-12-7` | -96.86 USD | 2026-12-15 |
| 91060 | missing_in_ledger | processor | `ext-2026-12-12-8` | -43.19 USD | 2026-12-15 |
| 91061 | missing_in_ledger | processor | `ext-2026-12-12-9` | -61.08 USD | 2026-12-15 |
| 91062 | missing_in_ledger | processor | `ext-2026-12-12-10` | -67.56 USD | 2026-12-15 |
| 91063 | missing_in_ledger | processor | `ext-2026-12-12-11` | -49.67 USD | 2026-12-15 |
| 91064 | missing_in_ledger | processor | `ext-2026-12-12-12` | -31.78 USD | 2026-12-15 |
| 91065 | missing_in_ledger | processor | `ext-2026-12-12-13` | -13.89 USD | 2026-12-15 |
| 91066 | missing_in_ledger | processor | `ext-2026-12-12-14` | -96.00 USD | 2026-12-15 |
| 152599 | amount_mismatch | ledger | `seed:18469421` | -82.08 USD | 2026-12-15 |
| 153058 | amount_mismatch | ledger | `seed:18470944` | -143.28 USD | 2026-12-15 |
| 153711 | amount_mismatch | ledger | `seed:18473123` | -174.92 USD | 2026-12-15 |
| 154089 | amount_mismatch | ledger | `seed:18474383` | -39.04 USD | 2026-12-15 |
| 155953 | amount_mismatch | ledger | `seed:18480601` | -136.52 USD | 2026-12-15 |
| 156357 | amount_mismatch | ledger | `seed:18481943` | -75.92 USD | 2026-12-15 |
| 156633 | amount_mismatch | ledger | `seed:18482863` | -71.08 USD | 2026-12-15 |
| 161182 | amount_mismatch | ledger | `seed:18498024` | -168.36 USD | 2026-12-15 |
| 162584 | amount_mismatch | ledger | `seed:18502702` | -122.04 USD | 2026-12-15 |
| 162892 | amount_mismatch | ledger | `seed:18503724` | -140.48 USD | 2026-12-15 |
| 163347 | amount_mismatch | ledger | `seed:18505243` | -86.00 USD | 2026-12-15 |
| 164161 | amount_mismatch | ledger | `seed:18507961` | -136.48 USD | 2026-12-15 |
| 165086 | amount_mismatch | ledger | `seed:18511042` | -96.72 USD | 2026-12-15 |
| 167160 | amount_mismatch | ledger | `seed:18517960` | 130.90 USD | 2026-12-15 |
| 167821 | unbooked_chargeback | processor | `chargeback:pt_0e33848222335244` | 32.12 USD | 2026-12-15 |
| 168111 | amount_mismatch | processor | `seed:18469421` | -77.47 USD | 2026-12-15 |
| 168557 | amount_mismatch | processor | `seed:18470944` | -141.39 USD | 2026-12-15 |
| 168779 | duplicate_in_processor | processor | `seed:18471684` | -186.12 USD | 2026-12-15 |
| 168920 | duplicate_in_processor | processor | `seed:18472163` | -66.00 USD | 2026-12-15 |
| 169200 | amount_mismatch | processor | `seed:18473123` | -172.39 USD | 2026-12-15 |
| 169572 | amount_mismatch | processor | `seed:18474383` | -39.60 USD | 2026-12-15 |
| 170147 | duplicate_in_processor | processor | `seed:18476345` | -58.44 USD | 2026-12-15 |
| 170180 | unbooked_chargeback | processor | `chargeback:pt_40a3d2cb5844eae9` | 187.92 USD | 2026-12-15 |
| 171017 | duplicate_in_processor | processor | `seed:18479304` | -53.76 USD | 2026-12-15 |
| 171173 | duplicate_in_processor | processor | `seed:18479841` | -48.60 USD | 2026-12-15 |
| 171396 | amount_mismatch | processor | `seed:18480601` | -141.28 USD | 2026-12-15 |
| 171794 | amount_mismatch | processor | `seed:18481943` | -76.98 USD | 2026-12-15 |
| 172064 | amount_mismatch | processor | `seed:18482863` | -75.08 USD | 2026-12-15 |
| 172264 | unbooked_chargeback | processor | `chargeback:pt_0b3ddf5afb13afd0` | 148.60 USD | 2026-12-15 |
| 172382 | duplicate_in_processor | processor | `seed:18483942` | -37.36 USD | 2026-12-15 |
| 173629 | unbooked_chargeback | processor | `chargeback:pt_779e43b4bb103bb5` | 161.28 USD | 2026-12-15 |
| 174080 | duplicate_in_processor | processor | `seed:18489720` | 187.80 USD | 2026-12-15 |
| 175356 | duplicate_in_processor | processor | `seed:18494083` | -64.20 USD | 2026-12-15 |
| 176040 | duplicate_in_processor | processor | `seed:18496384` | -159.32 USD | 2026-12-15 |
| 176521 | amount_mismatch | processor | `seed:18498024` | -170.44 USD | 2026-12-15 |
| 176783 | duplicate_in_processor | processor | `seed:18498905` | -32.32 USD | 2026-12-15 |
| 176938 | duplicate_in_processor | processor | `seed:18499443` | -177.84 USD | 2026-12-15 |
| 177691 | duplicate_in_processor | processor | `seed:18502002` | -105.60 USD | 2026-12-15 |
| 177898 | amount_mismatch | processor | `seed:18502702` | -119.77 USD | 2026-12-15 |
| 178201 | amount_mismatch | processor | `seed:18503724` | -142.88 USD | 2026-12-15 |
| 178646 | amount_mismatch | processor | `seed:18505243` | -89.38 USD | 2026-12-15 |
| 179438 | amount_mismatch | processor | `seed:18507961` | -135.41 USD | 2026-12-15 |
| 180342 | amount_mismatch | processor | `seed:18511042` | -100.52 USD | 2026-12-15 |
| 180373 | unbooked_chargeback | processor | `chargeback:pt_7ed896a60ac74581` | 107.80 USD | 2026-12-15 |
| 182375 | amount_mismatch | processor | `seed:18517960` | 127.71 USD | 2026-12-15 |

## Ledger integrity

- ok day_transactions_balanced: 0 unbalanced transactions posted that day (44 ms)
- ok books_sum_to_zero: all entries sum to 0 (971 ms)
- ok checkpoints_match_entries: 0 of 20 sampled checkpoints disagree with their entries (15 ms)
