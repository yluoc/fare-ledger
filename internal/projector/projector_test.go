package projector_test

import (
	"context"
	crand "crypto/rand"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	ledgerv1 "fareledger/gen/ledger/v1"
	"fareledger/internal/db"
	"fareledger/internal/projector"
)

// TestApplyBatchDeduplicates sends duplicates inside one batch and across
// batches, and checks that each entry counts exactly once.
func TestApplyBatchDeduplicates(t *testing.T) {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		t.Skip("DATABASE_URL is required")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	p := projector.New(pool, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))

	a, b := newUUID(), newUUID()
	base := 1<<50 + rand.Int64N(1<<40) // IDs that no real ledger entry uses
	ev := func(i int64, acct string, amt int64) *ledgerv1.EntryPosted {
		return &ledgerv1.EntryPosted{EntryId: base + i, AccountId: acct, Amount: amt}
	}
	steps := []struct {
		batch         []*ledgerv1.EntryPosted
		applied, dups int64
	}{
		{[]*ledgerv1.EntryPosted{ev(1, a, 100), ev(2, b, -100), ev(1, a, 100)}, 2, 1},
		{[]*ledgerv1.EntryPosted{ev(2, b, -100), ev(3, a, 5), ev(4, b, -5), ev(3, a, 5)}, 2, 2},
		{[]*ledgerv1.EntryPosted{ev(1, a, 100), ev(4, b, -5)}, 0, 2},
	}
	for i, s := range steps {
		applied, dups, err := p.ApplyBatch(ctx, s.batch)
		if err != nil {
			t.Fatal(err)
		}
		if applied != s.applied || dups != s.dups {
			t.Fatalf("batch %d: applied %d dups %d, want %d %d", i, applied, dups, s.applied, s.dups)
		}
	}
	for acct, want := range map[string][2]int64{a: {105, 2}, b: {-105, 2}} {
		var bal, n int64
		if err := pool.QueryRow(ctx, `SELECT balance, entries_applied FROM balance_projection
			WHERE account_id = $1::uuid`, acct).Scan(&bal, &n); err != nil {
			t.Fatal(err)
		}
		if bal != want[0] || n != want[1] {
			t.Fatalf("%s: balance %d over %d entries, want %d over %d", acct, bal, n, want[0], want[1])
		}
	}
}

func newUUID() string {
	b := make([]byte, 16)
	_, _ = crand.Read(b)
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}
