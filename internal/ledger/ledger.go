// Package ledger is a double-entry ledger on Postgres. Double-entry means
// every transfer moves money between at least two accounts, and its entries
// add up to zero.
//
// Invariants (rules that must always be true):
//   - every transaction's entries sum to zero (checked here, and again at
//     commit by a deferred constraint trigger);
//   - entries and transactions are append-only (never updated or deleted).
//     Balances are computed from entries; they are never stored as one
//     number that gets updated in place;
//   - a write with a given idempotency key takes effect at most once. A
//     retry with the same body gets the original result back;
//   - accounts without allow_negative never go below zero, even when many
//     spends happen at the same time (rows are locked in a fixed order
//     before the check);
//   - every entry creates an outbox row in the same DB transaction.
package ledger

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// EntryPostedTopic is the outbox topic. The partition key is the account ID,
// so all events for one account go to one Kafka partition and stay in order.
const EntryPostedTopic = "ledger.entry_posted"

type Ledger struct {
	pool *pgxpool.Pool
}

func New(pool *pgxpool.Pool) *Ledger { return &Ledger{pool: pool} }

func (l *Ledger) CreateAccount(ctx context.Context, kind, currency string, allowNegative bool) (Account, error) {
	if !currencyRE.MatchString(currency) {
		return Account{}, invalid("currency must be a 3-letter upper-case ISO code")
	}
	var a Account
	err := l.pool.QueryRow(ctx, `
		INSERT INTO accounts (kind, currency, allow_negative)
		VALUES ($1, $2, $3)
		RETURNING id::text, kind, currency, allow_negative, created_at`,
		kind, currency, allowNegative,
	).Scan(&a.ID, &a.Kind, &a.Currency, &a.AllowNegative, &a.CreatedAt)
	if isPgCode(err, "23514") { // check_violation: unknown kind
		return Account{}, invalid("unknown account kind %q", kind)
	}
	return a, err
}

func (l *Ledger) GetAccount(ctx context.Context, id string) (Account, error) {
	return getAccount(ctx, l.pool, id)
}

func getAccount(ctx context.Context, q querier, id string) (Account, error) {
	if !ValidAccountID(id) {
		return Account{}, ErrAccountNotFound
	}
	var a Account
	err := q.QueryRow(ctx, `
		SELECT id::text, kind, currency, allow_negative, created_at
		FROM accounts WHERE id = $1::text::uuid`, id,
	).Scan(&a.ID, &a.Kind, &a.Currency, &a.AllowNegative, &a.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Account{}, ErrAccountNotFound
	}
	return a, err
}

// Balance is the sum of the account's entries.
func (l *Ledger) Balance(ctx context.Context, accountID string) (int64, error) {
	if _, err := l.GetAccount(ctx, accountID); err != nil {
		return 0, err
	}
	return balance(ctx, l.pool, accountID)
}

type querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// dbtx is implemented by both *pgxpool.Pool and pgx.Tx.
type dbtx interface {
	querier
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// balance is the account's checkpoint (if there is one) plus the entries
// after it. It is one statement, so the checkpoint and the tail are read from
// the same snapshot.
func balance(ctx context.Context, q querier, accountID string) (int64, error) {
	var b int64
	err := q.QueryRow(ctx, `
		SELECT coalesce(cp.balance, 0) + coalesce((
			SELECT sum(e.amount) FROM entries e
			WHERE e.account_id = $1::text::uuid AND e.id > coalesce(cp.last_entry_id, 0)
		), 0)::bigint
		FROM (SELECT 1) AS one
		LEFT JOIN balance_checkpoints cp ON cp.account_id = $1::text::uuid`,
		accountID,
	).Scan(&b)
	return b, err
}

// Post saves a balanced transfer only once for each idempotency key.
func (l *Ledger) Post(ctx context.Context, req TransferRequest) (*Transaction, error) {
	tx, err := l.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after Commit

	out, err := l.PostTx(ctx, tx, req)
	if err != nil {
		return nil, err
	}
	if out.Replayed {
		return out, nil // nothing written; the deferred rollback ends the tx
	}
	// The deferred balance trigger runs at commit.
	if err := tx.Commit(ctx); err != nil {
		if isPgCode(err, "23514") {
			return nil, fmt.Errorf("%w: %v", ErrInvalidRequest, err)
		}
		return nil, err
	}
	return out, nil
}

// PostTx is Post, but it runs inside the caller's transaction. So a transfer
// and the caller's own writes (e.g. a charge changing state) commit together,
// all or nothing. The caller must commit; until then nothing is visible or
// final. If PostTx returns an error, the caller must roll back.
func (l *Ledger) PostTx(ctx context.Context, tx pgx.Tx, req TransferRequest) (*Transaction, error) {
	if err := req.Validate(); err != nil {
		return nil, err
	}
	hash := req.Hash()
	legs := req.sortedLegs()
	var err error

	// 1. Claim the idempotency key. Another request with the same key, running
	//    at the same time, waits here on the unique index until this
	//    transaction ends. If we commit, it sees our row and replays. If we
	//    roll back, it continues and does the work itself.
	out := &Transaction{
		IdempotencyKey: req.IdempotencyKey,
		Kind:           req.Kind,
		Currency:       req.Currency,
		Legs:           legs,
	}
	err = tx.QueryRow(ctx, `
		INSERT INTO transactions (idempotency_key, request_hash, kind, currency)
		VALUES ($1, $2, $3, $4)
		ON CONFLICT (idempotency_key) DO NOTHING
		RETURNING id::text, created_at`,
		req.IdempotencyKey, hash, req.Kind, req.Currency,
	).Scan(&out.ID, &out.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		// The key already exists. The INSERT waited until any running
		// transaction that owns the key finished. So under READ COMMITTED, the
		// next statement can see its row.
		return replay(ctx, tx, req.IdempotencyKey, hash)
	}
	if err != nil {
		return nil, err
	}

	// 2. Lock every account row, in account-ID order, so two transfers on
	//    the same accounts can never deadlock. Because of the lock, the
	//    balance check below and other spends from the same account run one
	//    at a time. The lock also makes each account's entry IDs go up in
	//    commit order (balance checkpoints depend on this). We use FOR NO KEY
	//    UPDATE, not FOR UPDATE: it still blocks other writers, but it does
	//    not block foreign-key checks (KEY SHARE) from rows that point to the
	//    account, such as a new charge or a balance checkpoint.
	ids := make([]string, len(legs))
	for i, leg := range legs {
		ids[i] = leg.AccountID
	}
	rows, err := tx.Query(ctx, `
		SELECT id::text, currency, allow_negative
		FROM accounts
		WHERE id = ANY($1::text[]::uuid[])
		ORDER BY id
		FOR NO KEY UPDATE`, ids)
	if err != nil {
		return nil, err
	}
	type acct struct {
		currency      string
		allowNegative bool
	}
	accts := make(map[string]acct, len(ids))
	for rows.Next() {
		var id string
		var a acct
		if err := rows.Scan(&id, &a.currency, &a.allowNegative); err != nil {
			rows.Close()
			return nil, err
		}
		accts[id] = a
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// 3. Check that accounts exist, currencies match, and no protected account goes negative.
	for _, leg := range legs {
		a, ok := accts[normaliseUUID(leg.AccountID)]
		if !ok {
			return nil, fmt.Errorf("%w: %s", ErrAccountNotFound, leg.AccountID)
		}
		if a.currency != req.Currency {
			return nil, fmt.Errorf("%w: account %s is %s, transfer is %s",
				ErrCurrencyMismatch, leg.AccountID, a.currency, req.Currency)
		}
		if leg.Amount < 0 && !a.allowNegative {
			bal, err := balance(ctx, tx, leg.AccountID)
			if err != nil {
				return nil, err
			}
			if bal+leg.Amount < 0 {
				return nil, fmt.Errorf("%w: account %s has %d, needs %d",
					ErrInsufficientFunds, leg.AccountID, bal, -leg.Amount)
			}
		}
	}

	// 4. Write entries and their outbox events in one statement.
	amounts := make([]int64, len(legs))
	for i, leg := range legs {
		amounts[i] = leg.Amount
	}
	if _, err := tx.Exec(ctx, `
		WITH ins AS (
			INSERT INTO entries (transaction_id, account_id, amount, currency)
			SELECT $1::text::uuid, a, m, $4
			FROM unnest($2::text[]::uuid[], $3::bigint[]) AS t(a, m)
			RETURNING id, account_id, amount, currency, created_at
		)
		INSERT INTO outbox (topic, partition_key, payload)
		SELECT $5, ins.account_id::text, jsonb_build_object(
			'entry_id',        ins.id,
			'transaction_id',  $1::text,
			'idempotency_key', $6::text,
			'kind',            $7::text,
			'account_id',      ins.account_id,
			'amount',          ins.amount,
			'currency',        ins.currency,
			'posted_at',       ins.created_at)
		FROM ins
		ORDER BY ins.id`,
		out.ID, ids, amounts, req.Currency, EntryPostedTopic, req.IdempotencyKey, req.Kind,
	); err != nil {
		return nil, err
	}

	return out, nil
}

// replay returns the transaction already saved under key, but only if the
// request body is the same as the one that created it.
func replay(ctx context.Context, q dbtx, key string, hash []byte) (*Transaction, error) {
	out := &Transaction{IdempotencyKey: key, Replayed: true}
	var storedHash []byte
	err := q.QueryRow(ctx, `
		SELECT id::text, request_hash, kind, currency, created_at
		FROM transactions WHERE idempotency_key = $1`, key,
	).Scan(&out.ID, &storedHash, &out.Kind, &out.Currency, &out.CreatedAt)
	if err != nil {
		return nil, fmt.Errorf("replay %q: %w", key, err)
	}
	if string(storedHash) != string(hash) {
		return nil, ErrIdempotencyConflict
	}
	rows, err := q.Query(ctx, `
		SELECT account_id::text, amount FROM entries
		WHERE transaction_id = $1::text::uuid ORDER BY account_id`, out.ID)
	if err != nil {
		return nil, err
	}
	out.Legs, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (Leg, error) {
		var leg Leg
		err := r.Scan(&leg.AccountID, &leg.Amount)
		return leg, err
	})
	return out, err
}

func isPgCode(err error, code string) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && strings.EqualFold(pgErr.Code, code)
}
