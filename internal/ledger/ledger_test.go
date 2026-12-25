package ledger_test

// Integration tests that run against a real Postgres. Set DATABASE_URL (see
// Makefile), or they are skipped. Each test creates its own accounts, so
// tests never need to empty (truncate) the append-only tables.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"pgregory.net/rapid"

	"fareledger/internal/db"
	"fareledger/internal/ledger"
)

var (
	poolOnce sync.Once
	pool     *pgxpool.Pool
	poolErr  error
)

func testLedger(t testing.TB) (*ledger.Ledger, *pgxpool.Pool) {
	t.Helper()
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		t.Skip("DATABASE_URL not set")
	}
	poolOnce.Do(func() {
		ctx := context.Background()
		pool, poolErr = pgxpool.New(ctx, url)
		if poolErr == nil {
			poolErr = db.Migrate(ctx, pool)
		}
	})
	if poolErr != nil {
		t.Fatal(poolErr)
	}
	return ledger.New(pool), pool
}

var keySeq atomic.Int64

// key returns an idempotency key that is unique across all test runs.
func key(t testing.TB) string {
	return fmt.Sprintf("%s/%d/%d", t.Name(), os.Getpid(), keySeq.Add(1))
}

func mustAccount(t testing.TB, l *ledger.Ledger, kind string, allowNeg bool) string {
	t.Helper()
	a, err := l.CreateAccount(context.Background(), kind, "USD", allowNeg)
	if err != nil {
		t.Fatal(err)
	}
	return a.ID
}

func mustBalance(t testing.TB, l *ledger.Ledger, id string) int64 {
	t.Helper()
	b, err := l.Balance(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// fund moves amount from a new processor clearing account into wallet.
func fund(t testing.TB, l *ledger.Ledger, wallet string, amount int64) {
	t.Helper()
	clearing := mustAccount(t, l, ledger.KindProcessorClearing, true)
	_, err := l.Post(context.Background(), ledger.TransferRequest{
		IdempotencyKey: key(t), Kind: "topup", Currency: "USD",
		Legs: []ledger.Leg{{AccountID: wallet, Amount: amount}, {AccountID: clearing, Amount: -amount}},
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestTopUpAndSpend(t *testing.T) {
	l, _ := testLedger(t)
	ctx := context.Background()
	wallet := mustAccount(t, l, ledger.KindRiderWallet, false)
	revenue := mustAccount(t, l, ledger.KindPlatformRevenue, false)

	fund(t, l, wallet, 1000)
	if _, err := l.Post(ctx, ledger.TransferRequest{
		IdempotencyKey: key(t), Kind: "fare", Currency: "USD",
		Legs: []ledger.Leg{{AccountID: wallet, Amount: -700}, {AccountID: revenue, Amount: 700}},
	}); err != nil {
		t.Fatal(err)
	}
	if got := mustBalance(t, l, wallet); got != 300 {
		t.Fatalf("wallet = %d, want 300", got)
	}
	if got := mustBalance(t, l, revenue); got != 700 {
		t.Fatalf("revenue = %d, want 700", got)
	}
}

func TestDuplicateRequestReplays(t *testing.T) {
	l, _ := testLedger(t)
	ctx := context.Background()
	wallet := mustAccount(t, l, ledger.KindRiderWallet, false)
	clearing := mustAccount(t, l, ledger.KindProcessorClearing, true)
	req := ledger.TransferRequest{
		IdempotencyKey: key(t), Kind: "topup", Currency: "USD",
		Legs: []ledger.Leg{{AccountID: wallet, Amount: 500}, {AccountID: clearing, Amount: -500}},
	}
	first, err := l.Post(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	// Same body, legs in a different order: still the same request.
	req.Legs[0], req.Legs[1] = req.Legs[1], req.Legs[0]
	second, err := l.Post(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if first.Replayed || !second.Replayed || first.ID != second.ID {
		t.Fatalf("first=%+v second=%+v", first, second)
	}
	if got := mustBalance(t, l, wallet); got != 500 {
		t.Fatalf("wallet = %d after a duplicate, want 500", got)
	}
}

func TestKeyReuseWithDifferentBodyIsRejected(t *testing.T) {
	l, _ := testLedger(t)
	ctx := context.Background()
	wallet := mustAccount(t, l, ledger.KindRiderWallet, false)
	clearing := mustAccount(t, l, ledger.KindProcessorClearing, true)
	k := key(t)
	post := func(amount int64) error {
		_, err := l.Post(ctx, ledger.TransferRequest{IdempotencyKey: k, Kind: "topup", Currency: "USD",
			Legs: []ledger.Leg{{AccountID: wallet, Amount: amount}, {AccountID: clearing, Amount: -amount}}})
		return err
	}
	if err := post(100); err != nil {
		t.Fatal(err)
	}
	if err := post(200); !errors.Is(err, ledger.ErrIdempotencyConflict) {
		t.Fatalf("got %v, want ErrIdempotencyConflict", err)
	}
	if got := mustBalance(t, l, wallet); got != 100 {
		t.Fatalf("wallet = %d, want 100", got)
	}
}

func TestRejections(t *testing.T) {
	l, _ := testLedger(t)
	ctx := context.Background()
	wallet := mustAccount(t, l, ledger.KindRiderWallet, false)
	revenue := mustAccount(t, l, ledger.KindPlatformRevenue, false)
	eur, err := l.CreateAccount(ctx, ledger.KindPlatformRevenue, "EUR", false)
	if err != nil {
		t.Fatal(err)
	}
	fund(t, l, wallet, 100)

	spend := func(to string, amount int64) error {
		_, err := l.Post(ctx, ledger.TransferRequest{IdempotencyKey: key(t), Kind: "fare", Currency: "USD",
			Legs: []ledger.Leg{{AccountID: wallet, Amount: -amount}, {AccountID: to, Amount: amount}}})
		return err
	}
	if err := spend(revenue, 101); !errors.Is(err, ledger.ErrInsufficientFunds) {
		t.Errorf("overdraw: got %v", err)
	}
	if err := spend(eur.ID, 10); !errors.Is(err, ledger.ErrCurrencyMismatch) {
		t.Errorf("currency: got %v", err)
	}
	if err := spend("11111111-1111-1111-1111-111111111111", 10); !errors.Is(err, ledger.ErrAccountNotFound) {
		t.Errorf("missing account: got %v", err)
	}
	if got := mustBalance(t, l, wallet); got != 100 {
		t.Fatalf("wallet = %d after rejected transfers, want 100", got)
	}
}

// Many clients send the same request at the same time (a retry storm after a
// timeout). Exactly one transaction must exist, and all callers see its ID.
func TestConcurrentDuplicateDeliveries(t *testing.T) {
	l, _ := testLedger(t)
	ctx := context.Background()
	wallet := mustAccount(t, l, ledger.KindRiderWallet, false)
	clearing := mustAccount(t, l, ledger.KindProcessorClearing, true)
	req := ledger.TransferRequest{IdempotencyKey: key(t), Kind: "topup", Currency: "USD",
		Legs: []ledger.Leg{{AccountID: wallet, Amount: 250}, {AccountID: clearing, Amount: -250}}}

	const n = 50
	ids := make([]string, n)
	var fresh atomic.Int32
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tx, err := l.Post(ctx, req)
			if err != nil {
				t.Error(err)
				return
			}
			ids[i] = tx.ID
			if !tx.Replayed {
				fresh.Add(1)
			}
		}()
	}
	wg.Wait()
	if fresh.Load() != 1 {
		t.Fatalf("%d callers wrote a transaction, want exactly 1", fresh.Load())
	}
	for _, id := range ids {
		if id != ids[0] {
			t.Fatalf("callers saw different transaction IDs: %s vs %s", id, ids[0])
		}
	}
	if got := mustBalance(t, l, wallet); got != 250 {
		t.Fatalf("wallet = %d, want 250", got)
	}
}

// Many different spends from one wallet at the same time must never take it
// below zero.
func TestConcurrentSpendsNeverOverdraw(t *testing.T) {
	l, _ := testLedger(t)
	ctx := context.Background()
	wallet := mustAccount(t, l, ledger.KindRiderWallet, false)
	revenue := mustAccount(t, l, ledger.KindPlatformRevenue, false)
	fund(t, l, wallet, 1000)

	const n = 100
	var ok, insufficient atomic.Int32
	var wg sync.WaitGroup
	for range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := l.Post(ctx, ledger.TransferRequest{IdempotencyKey: key(t), Kind: "fare", Currency: "USD",
				Legs: []ledger.Leg{{AccountID: wallet, Amount: -30}, {AccountID: revenue, Amount: 30}}})
			switch {
			case err == nil:
				ok.Add(1)
			case errors.Is(err, ledger.ErrInsufficientFunds):
				insufficient.Add(1)
			default:
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if ok.Load() != 33 || insufficient.Load() != n-33 {
		t.Fatalf("ok=%d insufficient=%d, want 33/%d", ok.Load(), insufficient.Load(), n-33)
	}
	if got := mustBalance(t, l, wallet); got != 10 {
		t.Fatalf("wallet = %d, want 10", got)
	}
}

// The database itself refuses history that is unbalanced or edited, even
// when the application code is skipped.
func TestDatabaseGuards(t *testing.T) {
	l, p := testLedger(t)
	ctx := context.Background()
	wallet := mustAccount(t, l, ledger.KindRiderWallet, false)
	fund(t, l, wallet, 100)

	if _, err := p.Exec(ctx, `UPDATE entries SET amount = 1000000 WHERE account_id = $1::text::uuid`, wallet); err == nil {
		t.Error("UPDATE on entries succeeded")
	}
	if _, err := p.Exec(ctx, `DELETE FROM entries WHERE account_id = $1::text::uuid`, wallet); err == nil {
		t.Error("DELETE on entries succeeded")
	}

	tx, err := p.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	var txID string
	if err := tx.QueryRow(ctx, `INSERT INTO transactions (idempotency_key, request_hash, kind, currency)
		VALUES ($1, '\x00', 'raw', 'USD') RETURNING id::text`, key(t)).Scan(&txID); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO entries (transaction_id, account_id, amount, currency)
		VALUES ($1::text::uuid, $2::text::uuid, 999, 'USD')`, txID, wallet); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err == nil {
		t.Fatal("unbalanced transaction committed")
	}
	if got := mustBalance(t, l, wallet); got != 100 {
		t.Fatalf("wallet = %d, want 100", got)
	}
}

func TestOutboxRowPerEntry(t *testing.T) {
	l, p := testLedger(t)
	ctx := context.Background()
	wallet := mustAccount(t, l, ledger.KindRiderWallet, false)
	clearing := mustAccount(t, l, ledger.KindProcessorClearing, true)
	tx, err := l.Post(ctx, ledger.TransferRequest{IdempotencyKey: key(t), Kind: "topup", Currency: "USD",
		Legs: []ledger.Leg{{AccountID: wallet, Amount: 42}, {AccountID: clearing, Amount: -42}}})
	if err != nil {
		t.Fatal(err)
	}
	rows, err := p.Query(ctx, `SELECT partition_key, (payload->>'amount')::bigint FROM outbox
		WHERE topic = $1 AND payload->>'transaction_id' = $2 ORDER BY partition_key`,
		ledger.EntryPostedTopic, tx.ID)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int64{}
	for rows.Next() {
		var k string
		var amt int64
		if err := rows.Scan(&k, &amt); err != nil {
			t.Fatal(err)
		}
		got[k] = amt
	}
	if len(got) != 2 || got[wallet] != 42 || got[clearing] != -42 {
		t.Fatalf("outbox = %v", got)
	}
}

// Property: for any list of random transfers (including retried keys and
// transfers that should fail), the ledger gives the same result as a simple
// in-memory model, balances sum to zero, and no protected account is ever
// negative.
func TestLedgerMatchesModel(t *testing.T) {
	l, _ := testLedger(t)
	rapid.Check(t, func(rt *rapid.T) {
		ctx := context.Background()
		nAccts := rapid.IntRange(2, 5).Draw(rt, "accounts")
		ids := make([]string, nAccts)
		allowNeg := make([]bool, nAccts)
		model := map[string]int64{}
		for i := range ids {
			allowNeg[i] = i == 0 // account 0 is the outside world
			kind := ledger.KindRiderWallet
			if allowNeg[i] {
				kind = ledger.KindProcessorClearing
			}
			ids[i] = mustAccount(t, l, kind, allowNeg[i])
		}

		type sent struct {
			req ledger.TransferRequest
			ok  bool
		}
		var history []sent
		steps := rapid.IntRange(1, 25).Draw(rt, "steps")
		for range steps {
			var req ledger.TransferRequest
			retry := len(history) > 0 && rapid.Bool().Draw(rt, "retry")
			if retry {
				req = history[rapid.IntRange(0, len(history)-1).Draw(rt, "which")].req
			} else {
				from := rapid.IntRange(0, nAccts-1).Draw(rt, "from")
				to := rapid.IntRange(0, nAccts-1).Filter(func(i int) bool { return i != from }).Draw(rt, "to")
				amt := rapid.Int64Range(1, 500).Draw(rt, "amount")
				req = ledger.TransferRequest{IdempotencyKey: key(t), Kind: "move", Currency: "USD",
					Legs: []ledger.Leg{{AccountID: ids[from], Amount: -amt}, {AccountID: ids[to], Amount: amt}}}
			}

			// Model: a new request succeeds only if the payer stays at zero or
			// above (or is allowed to go negative). A retry of a success changes
			// nothing. A retry of a failure is checked again, because a failure
			// does not use up the key.
			var prevOK bool
			for _, h := range history {
				if h.req.IdempotencyKey == req.IdempotencyKey && h.ok {
					prevOK = true
				}
			}
			payer, amt := req.Legs[0].AccountID, -req.Legs[0].Amount
			payerIdx := 0
			for i, id := range ids {
				if id == payer {
					payerIdx = i
				}
			}
			wantApply := !prevOK && (allowNeg[payerIdx] || model[payer] >= amt)

			tx, err := l.Post(ctx, req)
			switch {
			case wantApply && err != nil:
				rt.Fatalf("expected success, got %v", err)
			case !wantApply && !prevOK && !errors.Is(err, ledger.ErrInsufficientFunds):
				rt.Fatalf("expected insufficient funds, got %v", err)
			case prevOK && (err != nil || !tx.Replayed):
				rt.Fatalf("expected replay, got tx=%+v err=%v", tx, err)
			}
			if wantApply {
				model[payer] -= amt
				model[req.Legs[1].AccountID] += amt
			}
			history = append(history, sent{req: req, ok: err == nil})
		}

		var total int64
		for i, id := range ids {
			got := mustBalance(t, l, id)
			if got != model[id] {
				rt.Fatalf("account %d: ledger %d, model %d", i, got, model[id])
			}
			if !allowNeg[i] && got < 0 {
				rt.Fatalf("account %d is negative: %d", i, got)
			}
			total += got
		}
		if total != 0 {
			rt.Fatalf("balances sum to %d, not 0", total)
		}
	})
}
