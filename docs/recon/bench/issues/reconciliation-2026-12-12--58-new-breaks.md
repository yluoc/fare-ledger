# Reconciliation 2026-12-12: 58 new breaks

Labels: reconciliation

# Reconciliation report, 2026-12-12

Loaded 15222 ledger movements and 15229 settlement rows (0 skipped as before the first reconciled day); 30400 items changed state.

| | Items | Net amount |
|---|---:|---:|
| matched | 90476 | 0.00 |
| pending (within grace) | 426 | -25153.15 |
| break: amount_mismatch | 84 | -38.42 |
| break: duplicate_in_processor | 60 | 4623.82 |
| break: unbooked_chargeback | 20 | -2368.80 |

**Drift since 2026-12-10:** ledger -3094160.15, processor -3071223.60, drift -22936.55 = -25153.15 pending + 2216.60 in breaks. Load gap: 0.00.

Resolved today: 0. New breaks: 58. Stale breaks: 0.

## New breaks

| id | type | side | reference | amount | since |
|---:|---|---|---|---:|---|
| 63070 | amount_mismatch | ledger | `seed:18323520` | 67.90 USD | 2026-12-12 |
| 64325 | amount_mismatch | ledger | `seed:18327701` | -111.56 USD | 2026-12-12 |
| 65185 | amount_mismatch | ledger | `seed:18330563` | -97.96 USD | 2026-12-12 |
| 65324 | amount_mismatch | ledger | `seed:18331024` | -133.92 USD | 2026-12-12 |
| 65356 | amount_mismatch | ledger | `seed:18331140` | 220.10 USD | 2026-12-12 |
| 65376 | amount_mismatch | ledger | `seed:18331202` | -187.48 USD | 2026-12-12 |
| 65760 | amount_mismatch | ledger | `seed:18332482` | -138.52 USD | 2026-12-12 |
| 66101 | amount_mismatch | ledger | `seed:18333621` | -73.88 USD | 2026-12-12 |
| 67524 | amount_mismatch | ledger | `seed:18338362` | -167.32 USD | 2026-12-12 |
| 69563 | amount_mismatch | ledger | `seed:18345161` | -35.00 USD | 2026-12-12 |
| 69743 | amount_mismatch | ledger | `seed:18345761` | -34.20 USD | 2026-12-12 |
| 69945 | amount_mismatch | ledger | `seed:18346425` | -107.00 USD | 2026-12-12 |
| 70308 | amount_mismatch | ledger | `seed:18347642` | -154.32 USD | 2026-12-12 |
| 71318 | amount_mismatch | ledger | `seed:18351004` | -94.32 USD | 2026-12-12 |
| 72319 | amount_mismatch | ledger | `seed:18354343` | -94.64 USD | 2026-12-12 |
| 77890 | duplicate_in_processor | processor | `seed:18321283` | -172.56 USD | 2026-12-12 |
| 78423 | duplicate_in_processor | processor | `seed:18323101` | -128.52 USD | 2026-12-12 |
| 78545 | amount_mismatch | processor | `seed:18323520` | 69.72 USD | 2026-12-12 |
| 78806 | duplicate_in_processor | processor | `seed:18324400` | 45.80 USD | 2026-12-12 |
| 79144 | duplicate_in_processor | processor | `seed:18325541` | -110.52 USD | 2026-12-12 |
| 79353 | unbooked_chargeback | processor | `chargeback:pt_d75123aeddbfd4a3` | 64.56 USD | 2026-12-12 |
| 79424 | duplicate_in_processor | processor | `seed:18326483` | -148.88 USD | 2026-12-12 |
| 79647 | duplicate_in_processor | processor | `seed:18327242` | -87.88 USD | 2026-12-12 |
| 79782 | amount_mismatch | processor | `seed:18327701` | -109.13 USD | 2026-12-12 |
| 80035 | duplicate_in_processor | processor | `seed:18328563` | -108.40 USD | 2026-12-12 |
| 80127 | unbooked_chargeback | processor | `chargeback:pt_cae9c45b9c97623c` | 109.08 USD | 2026-12-12 |
| 80374 | duplicate_in_processor | processor | `seed:18329705` | -174.56 USD | 2026-12-12 |
| 80623 | amount_mismatch | processor | `seed:18330563` | -96.19 USD | 2026-12-12 |
| 80760 | amount_mismatch | processor | `seed:18331024` | -137.72 USD | 2026-12-12 |
| 80792 | amount_mismatch | processor | `seed:18331140` | 216.47 USD | 2026-12-12 |
| 80812 | amount_mismatch | processor | `seed:18331202` | -191.90 USD | 2026-12-12 |
| 81187 | amount_mismatch | processor | `seed:18332482` | -134.75 USD | 2026-12-12 |
| 81520 | amount_mismatch | processor | `seed:18333621` | -71.39 USD | 2026-12-12 |
| 81669 | duplicate_in_processor | processor | `seed:18334123` | -134.48 USD | 2026-12-12 |
| 82706 | duplicate_in_processor | processor | `seed:18337663` | -179.76 USD | 2026-12-12 |
| 82912 | amount_mismatch | processor | `seed:18338362` | -169.54 USD | 2026-12-12 |
| 83163 | duplicate_in_processor | processor | `seed:18339205` | -132.92 USD | 2026-12-12 |
| 83793 | duplicate_in_processor | processor | `seed:18341343` | -67.80 USD | 2026-12-12 |
| 83865 | duplicate_in_processor | processor | `seed:18341584` | -52.32 USD | 2026-12-12 |
| 84001 | duplicate_in_processor | processor | `seed:18342043` | -89.48 USD | 2026-12-12 |
| 84268 | duplicate_in_processor | processor | `seed:18342960` | 194.15 USD | 2026-12-12 |
| 84916 | amount_mismatch | processor | `seed:18345161` | -30.77 USD | 2026-12-12 |
| 85089 | amount_mismatch | processor | `seed:18345761` | -32.55 USD | 2026-12-12 |
| 85289 | amount_mismatch | processor | `seed:18346425` | -102.49 USD | 2026-12-12 |
| 85641 | amount_mismatch | processor | `seed:18347642` | -152.21 USD | 2026-12-12 |
| 86411 | duplicate_in_processor | processor | `seed:18350264` | -161.56 USD | 2026-12-12 |
| 86628 | amount_mismatch | processor | `seed:18351004` | -94.96 USD | 2026-12-12 |
| 86756 | unbooked_chargeback | processor | `chargeback:pt_6e465fc0adae0c3d` | 67.24 USD | 2026-12-12 |
| 86913 | duplicate_in_processor | processor | `seed:18351965` | -150.28 USD | 2026-12-12 |
| 87032 | duplicate_in_processor | processor | `seed:18352364` | -166.48 USD | 2026-12-12 |
| 87614 | amount_mismatch | processor | `seed:18354343` | -94.05 USD | 2026-12-12 |
| 88594 | unbooked_chargeback | processor | `chargeback:pt_debb9ed206f27c1e` | 160.96 USD | 2026-12-12 |
| 89443 | duplicate_in_processor | processor | `seed:18360584` | -165.68 USD | 2026-12-12 |
| 89456 | duplicate_in_processor | processor | `seed:18360624` | -43.92 USD | 2026-12-12 |
| 89927 | duplicate_in_processor | processor | `seed:18362241` | -108.84 USD | 2026-12-12 |
| 89966 | unbooked_chargeback | processor | `chargeback:pt_429e60eef8f219ae` | 70.04 USD | 2026-12-12 |
| 90800 | unbooked_chargeback | processor | `chargeback:pt_84d8afe600e07f10` | 164.68 USD | 2026-12-12 |
| 90843 | duplicate_in_processor | processor | `seed:18365362` | -165.00 USD | 2026-12-12 |

## Ledger integrity

- ok day_transactions_balanced: 0 unbalanced transactions posted that day (43 ms)
- ok books_sum_to_zero: all entries sum to 0 (996 ms)
- ok checkpoints_match_entries: 0 of 20 sampled checkpoints disagree with their entries (333 ms)
