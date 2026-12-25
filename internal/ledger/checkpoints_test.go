package ledger_test

import (
	"context"
	"math/rand/v2"
	"testing"
	"time"

	"fareledger/internal/ledger"
)

func rawSum(t *testing.T, id string) int64 {
	t.Helper()
	_, p := testLedger(t)
	var s int64
	if err := p.QueryRow(context.Background(),
		`SELECT coalesce(sum(amount), 0)::bigint FROM entries WHERE account_id = $1::text::uuid`, id).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

// Checkpoints are only safe if entry IDs are given out in time order (see
// RefreshCheckpoint). A cached identity sequence would break that without
// any error.
func TestEntriesSequenceIsUncached(t *testing.T) {
	_, p := testLedger(t)
	var cache int64
	if err := p.QueryRow(context.Background(), `
		SELECT s.cache_size FROM pg_sequences s
		WHERE (s.schemaname || '.' || s.sequencename)::regclass = pg_get_serial_sequence('entries', 'id')::regclass`,
	).Scan(&cache); err != nil {
		t.Fatal(err)
	}
	if cache != 1 {
		t.Fatalf("entries id sequence has CACHE %d; balance checkpoints require CACHE 1", cache)
	}
}

func TestCheckpointedBalanceMatchesSum(t *testing.T) {
	l, _ := testLedger(t)
	ctx := context.Background()
	hot := mustAccount(t, l, ledger.KindPlatformRevenue, true)
	others := []string{
		mustAccount(t, l, ledger.KindProcessorClearing, true),
		mustAccount(t, l, ledger.KindProcessorClearing, true),
	}
	post := func(n int) {
		for range n {
			amt := rand.Int64N(1000) + 1
			if rand.IntN(2) == 0 {
				amt = -amt
			}
			if _, err := l.Post(ctx, ledger.TransferRequest{IdempotencyKey: key(t), Kind: "move", Currency: "USD",
				Legs: []ledger.Leg{{AccountID: hot, Amount: amt}, {AccountID: others[rand.IntN(2)], Amount: -amt}}}); err != nil {
				t.Fatal(err)
			}
		}
	}
	check := func(when string) {
		for _, id := range append(others, hot) {
			if got, want := mustBalance(t, l, id), rawSum(t, id); got != want {
				t.Fatalf("%s: balance %d, raw sum %d", when, got, want)
			}
		}
	}
	post(40)
	check("no checkpoint")
	if err := l.RefreshCheckpoint(ctx, hot); err != nil {
		t.Fatal(err)
	}
	check("checkpoint, empty tail")
	post(25)
	check("checkpoint + tail")
	if err := l.RefreshCheckpoint(ctx, hot); err != nil {
		t.Fatal(err)
	}
	if err := l.RefreshCheckpoint(ctx, hot); err != nil { // no new entries: does nothing
		t.Fatal(err)
	}
	check("second checkpoint")

	n, err := l.RefreshHotCheckpoints(ctx, 1)
	if err != nil || n == 0 {
		t.Fatalf("hot refresh: %d %v", n, err)
	}
	check("after hot refresh")
}

// A checkpoint taken while a transfer to the account is still running (not
// committed yet) must not lose that transfer after it commits.
func TestCheckpointDuringInFlightTransfer(t *testing.T) {
	l, p := testLedger(t)
	ctx := context.Background()
	a := mustAccount(t, l, ledger.KindPlatformRevenue, true)
	b := mustAccount(t, l, ledger.KindProcessorClearing, true)
	move := func(amt int64) ledger.TransferRequest {
		return ledger.TransferRequest{IdempotencyKey: key(t), Kind: "move", Currency: "USD",
			Legs: []ledger.Leg{{AccountID: a, Amount: amt}, {AccountID: b, Amount: -amt}}}
	}
	if _, err := l.Post(ctx, move(10)); err != nil {
		t.Fatal(err)
	}

	tx, err := p.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := l.PostTx(ctx, tx, move(7)); err != nil { // inserted, not committed
		t.Fatal(err)
	}
	if err := l.RefreshCheckpoint(ctx, a); err != nil { // sees only the 10
		t.Fatal(err)
	}
	// Meanwhile another transfer on a waits for the lock held by tx.
	done := make(chan error, 1)
	go func() { _, err := l.Post(ctx, move(100)); done <- err }()
	time.Sleep(100 * time.Millisecond)
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := l.RefreshCheckpoint(ctx, a); err != nil {
		t.Fatal(err)
	}
	if got := mustBalance(t, l, a); got != 117 || rawSum(t, a) != 117 {
		t.Fatalf("balance %d, raw %d, want 117", got, rawSum(t, a))
	}
}

// Entries and their transaction have the same created_at (both default to
// now(), which does not change inside one DB transaction). Reconciliation
// queries depend on this to filter both tables by a time range.
func TestEntriesShareTransactionTimestamp(t *testing.T) {
	l, p := testLedger(t)
	ctx := context.Background()
	a := mustAccount(t, l, ledger.KindPlatformRevenue, true)
	b := mustAccount(t, l, ledger.KindProcessorClearing, true)
	tx, err := l.Post(ctx, ledger.TransferRequest{IdempotencyKey: key(t), Kind: "move", Currency: "USD",
		Legs: []ledger.Leg{{AccountID: a, Amount: 1}, {AccountID: b, Amount: -1}}})
	if err != nil {
		t.Fatal(err)
	}
	var mismatched int
	if err := p.QueryRow(ctx, `SELECT count(*) FROM entries e JOIN transactions t ON t.id = e.transaction_id
		WHERE t.id = $1::text::uuid AND e.created_at <> t.created_at`, tx.ID).Scan(&mismatched); err != nil {
		t.Fatal(err)
	}
	if mismatched != 0 {
		t.Fatalf("%d entries with a created_at different from their transaction", mismatched)
	}
}
