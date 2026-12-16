# Reconciliation 2026-12-13: 73 new breaks

Labels: reconciliation

# Reconciliation report, 2026-12-13

Loaded 15221 ledger movements and 15290 settlement rows (0 skipped as before the first reconciled day); 30557 items changed state.

| | Items | Net amount |
|---|---:|---:|
| matched | 120960 | 0.00 |
| pending (within grace) | 380 | -20763.36 |
| break: missing_in_processor | 12 | -881.21 |
| break: missing_in_ledger | 15 | 709.39 |
| break: amount_mismatch | 110 | -24.95 |
| break: duplicate_in_processor | 73 | 5504.06 |
| break: unbooked_chargeback | 27 | -2994.64 |

**Drift since 2026-12-10:** ledger -4111566.19, processor -4093115.48, drift -18450.71 = -20763.36 pending + 2312.65 in breaks. Load gap: 0.00.

Resolved today: 0. New breaks: 73. Stale breaks: 0.

## New breaks

| id | type | side | reference | amount | since |
|---:|---|---|---|---:|---|
| 2492 | missing_in_processor | ledger | `seed:18222180` | 159.35 USD | 2026-12-13 |
| 2670 | missing_in_processor | ledger | `seed:18222764` | -46.52 USD | 2026-12-13 |
| 4773 | missing_in_processor | ledger | `seed:18229781` | -108.44 USD | 2026-12-13 |
| 6205 | missing_in_processor | ledger | `seed:18234545` | -56.68 USD | 2026-12-13 |
| 6721 | missing_in_processor | ledger | `seed:18236265` | -146.60 USD | 2026-12-13 |
| 7011 | missing_in_processor | ledger | `seed:18237241` | -51.00 USD | 2026-12-13 |
| 7540 | missing_in_processor | ledger | `seed:18239002` | -89.44 USD | 2026-12-13 |
| 7609 | missing_in_processor | ledger | `seed:18239225` | -78.96 USD | 2026-12-13 |
| 9795 | missing_in_processor | ledger | `seed:18246521` | -108.04 USD | 2026-12-13 |
| 10438 | missing_in_processor | ledger | `seed:18248662` | -128.56 USD | 2026-12-13 |
| 13504 | missing_in_processor | ledger | `seed:18258882` | -163.68 USD | 2026-12-13 |
| 13758 | missing_in_processor | ledger | `seed:18259724` | -62.64 USD | 2026-12-13 |
| 30157 | missing_in_ledger | processor | `ext-2026-12-10-0` | -79.61 USD | 2026-12-13 |
| 30158 | missing_in_ledger | processor | `ext-2026-12-10-1` | -97.50 USD | 2026-12-13 |
| 30159 | missing_in_ledger | processor | `ext-2026-12-10-2` | -15.39 USD | 2026-12-13 |
| 30160 | missing_in_ledger | processor | `ext-2026-12-10-3` | -33.28 USD | 2026-12-13 |
| 30161 | missing_in_ledger | processor | `ext-2026-12-10-4` | -51.17 USD | 2026-12-13 |
| 30162 | missing_in_ledger | processor | `ext-2026-12-10-5` | -69.06 USD | 2026-12-13 |
| 30163 | missing_in_ledger | processor | `ext-2026-12-10-6` | -86.95 USD | 2026-12-13 |
| 30164 | missing_in_ledger | processor | `ext-2026-12-10-7` | -4.84 USD | 2026-12-13 |
| 30165 | missing_in_ledger | processor | `ext-2026-12-10-8` | -36.49 USD | 2026-12-13 |
| 30166 | missing_in_ledger | processor | `ext-2026-12-10-9` | -54.38 USD | 2026-12-13 |
| 30167 | missing_in_ledger | processor | `ext-2026-12-10-10` | -23.30 USD | 2026-12-13 |
| 30168 | missing_in_ledger | processor | `ext-2026-12-10-11` | -5.41 USD | 2026-12-13 |
| 30169 | missing_in_ledger | processor | `ext-2026-12-10-12` | -59.08 USD | 2026-12-13 |
| 30170 | missing_in_ledger | processor | `ext-2026-12-10-13` | -41.19 USD | 2026-12-13 |
| 30171 | missing_in_ledger | processor | `ext-2026-12-10-14` | -51.74 USD | 2026-12-13 |
| 91499 | amount_mismatch | ledger | `seed:18367520` | 85.65 USD | 2026-12-13 |
| 92107 | amount_mismatch | ledger | `seed:18369542` | -54.64 USD | 2026-12-13 |
| 93805 | amount_mismatch | ledger | `seed:18375202` | -149.88 USD | 2026-12-13 |
| 93968 | amount_mismatch | ledger | `seed:18375743` | -84.40 USD | 2026-12-13 |
| 97478 | amount_mismatch | ledger | `seed:18387443` | -113.40 USD | 2026-12-13 |
| 97655 | amount_mismatch | ledger | `seed:18388040` | 72.50 USD | 2026-12-13 |
| 98760 | amount_mismatch | ledger | `seed:18391721` | -29.68 USD | 2026-12-13 |
| 98922 | amount_mismatch | ledger | `seed:18392261` | -32.84 USD | 2026-12-13 |
| 99940 | amount_mismatch | ledger | `seed:18395645` | -70.12 USD | 2026-12-13 |
| 100788 | amount_mismatch | ledger | `seed:18398481` | -144.64 USD | 2026-12-13 |
| 102842 | amount_mismatch | ledger | `seed:18405323` | -172.08 USD | 2026-12-13 |
| 103982 | amount_mismatch | ledger | `seed:18409123` | -116.12 USD | 2026-12-13 |
| 106119 | amount_mismatch | ledger | `seed:18416244` | -106.76 USD | 2026-12-13 |
| 107052 | amount_mismatch | processor | `seed:18367520` | 88.99 USD | 2026-12-13 |
| 107387 | duplicate_in_processor | processor | `seed:18368644` | -136.52 USD | 2026-12-13 |
| 107651 | amount_mismatch | processor | `seed:18369542` | -58.52 USD | 2026-12-13 |
| 109319 | amount_mismatch | processor | `seed:18375202` | -152.54 USD | 2026-12-13 |
| 109478 | amount_mismatch | processor | `seed:18375743` | -84.94 USD | 2026-12-13 |
| 109514 | unbooked_chargeback | processor | `chargeback:pt_e58bd541b5570027` | 120.36 USD | 2026-12-13 |
| 109861 | duplicate_in_processor | processor | `seed:18377040` | 108.65 USD | 2026-12-13 |
| 109894 | unbooked_chargeback | processor | `chargeback:pt_88ba02532afb257c` | 60.36 USD | 2026-12-13 |
| 110656 | unbooked_chargeback | processor | `chargeback:pt_270074652ed0ee9a` | 43.60 USD | 2026-12-13 |
| 110874 | duplicate_in_processor | processor | `seed:18380461` | -58.28 USD | 2026-12-13 |
| 111109 | duplicate_in_processor | processor | `seed:18381260` | 67.35 USD | 2026-12-13 |
| 111289 | duplicate_in_processor | processor | `seed:18381865` | -186.52 USD | 2026-12-13 |
| 111941 | unbooked_chargeback | processor | `chargeback:pt_9be362d48614839c` | 81.32 USD | 2026-12-13 |
| 112105 | duplicate_in_processor | processor | `seed:18384641` | -116.04 USD | 2026-12-13 |
| 112927 | amount_mismatch | processor | `seed:18387443` | -113.72 USD | 2026-12-13 |
| 113102 | amount_mismatch | processor | `seed:18388040` | 75.36 USD | 2026-12-13 |
| 113890 | unbooked_chargeback | processor | `chargeback:pt_f92e362a77ad7c4a` | 118.40 USD | 2026-12-13 |
| 113958 | duplicate_in_processor | processor | `seed:18390925` | -151.48 USD | 2026-12-13 |
| 114184 | amount_mismatch | processor | `seed:18391721` | -31.08 USD | 2026-12-13 |
| 114341 | amount_mismatch | processor | `seed:18392261` | -35.92 USD | 2026-12-13 |
| 115337 | amount_mismatch | processor | `seed:18395645` | -67.49 USD | 2026-12-13 |
| 116074 | duplicate_in_processor | processor | `seed:18398161` | -55.28 USD | 2026-12-13 |
| 116167 | amount_mismatch | processor | `seed:18398481` | -147.82 USD | 2026-12-13 |
| 117014 | unbooked_chargeback | processor | `chargeback:pt_79d873dfc7f8738e` | 64.00 USD | 2026-12-13 |
| 117062 | unbooked_chargeback | processor | `chargeback:pt_696c92dfbeecc803` | 137.80 USD | 2026-12-13 |
| 117487 | duplicate_in_processor | processor | `seed:18402942` | -67.92 USD | 2026-12-13 |
| 118051 | duplicate_in_processor | processor | `seed:18404860` | 203.60 USD | 2026-12-13 |
| 118190 | amount_mismatch | processor | `seed:18405323` | -174.06 USD | 2026-12-13 |
| 118568 | duplicate_in_processor | processor | `seed:18406602` | -179.64 USD | 2026-12-13 |
| 119307 | amount_mismatch | processor | `seed:18409123` | -120.44 USD | 2026-12-13 |
| 119873 | duplicate_in_processor | processor | `seed:18411045` | -184.84 USD | 2026-12-13 |
| 120422 | duplicate_in_processor | processor | `seed:18412904` | -123.32 USD | 2026-12-13 |
| 121400 | amount_mismatch | processor | `seed:18416244` | -107.70 USD | 2026-12-13 |

## Ledger integrity

- ok day_transactions_balanced: 0 unbalanced transactions posted that day (39 ms)
- ok books_sum_to_zero: all entries sum to 0 (981 ms)
- ok checkpoints_match_entries: 0 of 20 sampled checkpoints disagree with their entries (25 ms)
