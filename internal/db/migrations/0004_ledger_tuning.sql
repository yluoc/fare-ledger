-- migrate:no-transaction
-- Query tuning, based on measurements with 50M entries (docs/benchmarks.md).
-- Indexes are built CONCURRENTLY, so the live ledger can still accept writes
-- while they are being built.

-- One index is used for three things: balances (index-only scan of amount),
-- recent activity (ordered by id) and checkpoint tails (id > last_entry_id).
-- It replaces the plain account_id index.
CREATE INDEX CONCURRENTLY IF NOT EXISTS entries_account_id_id_idx
    ON entries (account_id, id) INCLUDE (amount);
DROP INDEX CONCURRENTLY IF EXISTS entries_account_id_idx;

-- Entries and transactions are added in time order. So BRIN indexes on
-- created_at are very small (~170 kB for 50M rows), and they let time-range
-- scans (daily totals, reconciliation) skip everything outside the range.
-- A BRIN index is always read in full, so every query pays for its size.
-- In our measurements, 128 pages per range was better than 32, both for the
-- range scans and for the account queries the planner combines it with.
-- An entry's created_at is always the same as its transaction's (both are
-- now() of one DB transaction). So range queries can filter and join both
-- tables on it.
CREATE INDEX CONCURRENTLY IF NOT EXISTS entries_created_at_brin
    ON entries USING brin (created_at) WITH (pages_per_range = 128);
CREATE INDEX CONCURRENTLY IF NOT EXISTS transactions_created_at_brin
    ON transactions USING brin (created_at) WITH (pages_per_range = 128);

-- Balance checkpoints: a saved balance, so we do not have to add up every
-- entry each time.
-- balance = checkpoint.balance + sum of the account's entries after
-- checkpoint.last_entry_id. Written only while holding the account row lock
-- (see ledger.RefreshCheckpoint for why that matters).
CREATE TABLE IF NOT EXISTS balance_checkpoints (
    account_id    uuid        PRIMARY KEY REFERENCES accounts (id),
    last_entry_id bigint      NOT NULL,
    balance       bigint      NOT NULL,
    entry_count   bigint      NOT NULL,
    updated_at    timestamptz NOT NULL DEFAULT now()
);

-- The last entry ID read by the hot-account scan. The next scan of new
-- entries starts from here.
CREATE TABLE IF NOT EXISTS checkpoint_scan_state (
    singleton     boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    last_entry_id bigint  NOT NULL
);
