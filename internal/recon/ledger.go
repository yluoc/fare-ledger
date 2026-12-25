package recon

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// LedgerMovement is one entry on a processor_clearing account: money that
// went in or out through the processor.
type LedgerMovement struct {
	EntryID  int64
	Key      string // the transaction's idempotency key = merchant reference
	Kind     string
	Amount   int64
	Currency string
	Date     time.Time
}

type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// LedgerMovements returns the entries that move money to or from the
// processor, posted on date (UTC). entries.created_at is the same as the
// transaction's timestamp (TestEntriesShareTransactionTimestamp), so we
// filter the day on entries, and the query can use their BRIN index.
func LedgerMovements(ctx context.Context, q querier, date time.Time) ([]LedgerMovement, error) {
	rows, err := q.Query(ctx, `
		SELECT e.id, t.idempotency_key, t.kind, e.amount, e.currency
		FROM entries e
		JOIN transactions t ON t.id = e.transaction_id
		WHERE e.account_id IN (SELECT id FROM accounts WHERE kind = 'processor_clearing')
		  AND e.created_at >= $1::date AND e.created_at < $1::date + 1
		ORDER BY e.id`, date)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (LedgerMovement, error) {
		m := LedgerMovement{Date: date}
		return m, r.Scan(&m.EntryID, &m.Key, &m.Kind, &m.Amount, &m.Currency)
	})
}

// clearingTotal sums processor_clearing entries posted in [from, to] (dates,
// both included), read directly from the ledger. We use it to check that
// loading did not lose anything.
func clearingTotal(ctx context.Context, q querier, from, to time.Time) (int64, error) {
	var n int64
	err := q.QueryRow(ctx, `
		SELECT coalesce(sum(e.amount), 0)::bigint FROM entries e
		WHERE e.account_id IN (SELECT id FROM accounts WHERE kind = 'processor_clearing')
		  AND e.created_at >= $1::date AND e.created_at < $2::date + 1`, from, to).Scan(&n)
	return n, err
}
