package ledger

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// RefreshCheckpoint folds the account's entries since its last checkpoint
// into the checkpoint, so later balance reads only sum the short tail.
//
// The danger with checkpoints: entry IDs are assigned at INSERT, not COMMIT.
// If an entry with id 100 could commit after entry 105 of the same account,
// a checkpoint taken in between (last_entry_id = 105) would leave entry 100
// below the checkpoint and outside every tail, lost from the balance forever.
//
// That cannot happen here, for two reasons that must both stay true:
//  1. Post locks every account it writes (FOR NO KEY UPDATE) until it commits, so
//     writes to one account are serialised: each starts after the previous
//     one committed.
//  2. entries.id comes from an identity sequence with CACHE 1, so IDs are
//     handed out in real time order across all sessions. (With CACHE n, each
//     session pre-allocates a block and a later insert can get a lower ID.)
//
// So an account's entry IDs increase in commit order, and when the
// checkpointer sees committed entries up to N, every entry of that account
// with an ID below N is already committed. No lock is needed, which keeps
// the checkpointer off the hot accounts' write path.
// TestEntriesSequenceIsUncached and TestCheckpointDuringInFlightTransfer
// guard both facts.
func (l *Ledger) RefreshCheckpoint(ctx context.Context, accountID string) error {
	if _, err := l.GetAccount(ctx, accountID); err != nil {
		return err
	}
	// Concurrent refreshes of one account are harmless: each writes a
	// (last_entry_id, balance) pair that is consistent on its own.
	_, err := l.pool.Exec(ctx, `
		WITH cp AS (
			SELECT coalesce(max(last_entry_id), 0) AS last_id,
			       coalesce(max(balance), 0)       AS balance,
			       coalesce(max(entry_count), 0)   AS n
			FROM balance_checkpoints WHERE account_id = $1::text::uuid
		), tail AS (
			SELECT max(e.id) AS last_id, sum(e.amount) AS amount, count(*) AS n
			FROM entries e, cp
			WHERE e.account_id = $1::text::uuid AND e.id > cp.last_id
		)
		INSERT INTO balance_checkpoints (account_id, last_entry_id, balance, entry_count)
		SELECT $1::text::uuid, tail.last_id, cp.balance + tail.amount, cp.n + tail.n
		FROM cp, tail
		WHERE tail.n > 0
		ON CONFLICT (account_id) DO UPDATE SET
			last_entry_id = EXCLUDED.last_entry_id,
			balance       = EXCLUDED.balance,
			entry_count   = EXCLUDED.entry_count,
			updated_at    = now()
		WHERE balance_checkpoints.last_entry_id < EXCLUDED.last_entry_id`, accountID)
	return err
}

// RefreshHotCheckpoints refreshes the checkpoints of accounts that received
// at least minNew entries since the previous call, and returns how many it
// refreshed. Run it periodically (cmd/ledger-maint).
//
// It is a heuristic for choosing accounts, not part of correctness: an
// account that is skipped just keeps a longer tail. Quiet accounts have short
// tails anyway; this keeps the hot ones (platform revenue, busy drivers) at
// a few thousand tail entries instead of millions.
func (l *Ledger) RefreshHotCheckpoints(ctx context.Context, minNew int64) (int, error) {
	var from, to int64
	if err := l.pool.QueryRow(ctx, `
		SELECT coalesce((SELECT last_entry_id FROM checkpoint_scan_state), 0),
		       coalesce((SELECT max(id) FROM entries), 0)`).Scan(&from, &to); err != nil {
		return 0, err
	}
	if to <= from {
		return 0, nil
	}
	rows, err := l.pool.Query(ctx, `
		SELECT account_id::text FROM entries
		WHERE id > $1 AND id <= $2
		GROUP BY account_id HAVING count(*) >= $3`, from, to, minNew)
	if err != nil {
		return 0, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, err
	}
	for _, id := range ids {
		if err := l.RefreshCheckpoint(ctx, id); err != nil {
			return 0, err
		}
	}
	_, err = l.pool.Exec(ctx, `
		INSERT INTO checkpoint_scan_state (last_entry_id) VALUES ($1)
		ON CONFLICT (singleton) DO UPDATE SET last_entry_id = EXCLUDED.last_entry_id`, to)
	return len(ids), err
}
