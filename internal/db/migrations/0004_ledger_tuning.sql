-- migrate:no-transaction
-- Query tuning, from measurements on 50M entries (docs/benchmarks.md).
-- Indexes are built CONCURRENTLY so a live ledger keeps accepting writes.

-- One index serves balances (index-only scan of amount), recent activity
-- (ordered by id) and checkpoint tails (id > last_entry_id). Replaces the
-- plain account_id index.
CREATE INDEX CONCURRENTLY IF NOT EXISTS entries_account_id_id_idx
    ON entries (account_id, id) INCLUDE (amount);
DROP INDEX CONCURRENTLY IF EXISTS entries_account_id_idx;

-- Entries and transactions are appended in time order, so BRIN indexes on
-- created_at are tiny (~170 kB for 50M rows) and let time-range scans (daily
-- totals, reconciliation) skip everything outside the range. A BRIN index is
-- always read whole, so its size is a per-query cost: 128 pages per range
-- measured better than 32 for both the range scans and the account queries
-- the planner combines it with. An entry's created_at always equals its
-- transaction's (both are now() of one DB transaction), so range queries can
-- filter and join both tables on it.
CREATE INDEX CONCURRENTLY IF NOT EXISTS entries_created_at_brin
    ON entries USING brin (created_at) WITH (pages_per_range = 128);
CREATE INDEX CONCURRENTLY IF NOT EXISTS transactions_created_at_brin
    ON transactions USING brin (created_at) WITH (pages_per_range = 128);

-- Balance checkpoints: balance = checkpoint.balance + sum of the account's
-- entries after checkpoint.last_entry_id. Written only while holding the
-- account row lock (see ledger.RefreshCheckpoint for why that matters).
CREATE TABLE IF NOT EXISTS balance_checkpoints (
    account_id    uuid        PRIMARY KEY REFERENCES accounts (id),
    last_entry_id bigint      NOT NULL,
    balance       bigint      NOT NULL,
    entry_count   bigint      NOT NULL,
    updated_at    timestamptz NOT NULL DEFAULT now()
);

-- Where the hot-account scan of new entries resumes.
CREATE TABLE IF NOT EXISTS checkpoint_scan_state (
    singleton     boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    last_entry_id bigint  NOT NULL
);
