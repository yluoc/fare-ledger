package db_test

import (
	"context"
	"fmt"
	"math/rand/v2"
	"net/url"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"fareledger/internal/db"
)

// TestConcurrentMigratorsOnEmptyDatabase starts several migrators at the same
// time on a new database, like replicas that start together in a new
// environment. Migration 0004 builds indexes CONCURRENTLY, which waits for
// every transaction that holds an older snapshot. A migrator that is waiting
// inside `SELECT pg_advisory_lock()` is such a transaction, and it waits for
// the lock holder. That is a deadlock. Postgres breaks it by cancelling one
// side, and this can leave an INVALID index behind.
func TestConcurrentMigratorsOnEmptyDatabase(t *testing.T) {
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		t.Skip("DATABASE_URL is required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	admin, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	name := fmt.Sprintf("migrate_test_%d", rand.Uint32())
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = admin.Exec(context.Background(), "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
	})
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name

	const migrators = 4
	pools := make([]*pgxpool.Pool, migrators)
	for i := range pools {
		if pools[i], err = pgxpool.New(ctx, u.String()); err != nil {
			t.Fatal(err)
		}
		defer pools[i].Close()
	}
	errs := make([]error, migrators)
	var wg sync.WaitGroup
	for i := range migrators {
		wg.Go(func() { errs[i] = db.Migrate(ctx, pools[i]) })
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("migrator %d: %v", i, err)
		}
	}

	var invalid int
	if err := pools[0].QueryRow(ctx,
		`SELECT count(*) FROM pg_index WHERE NOT indisvalid`).Scan(&invalid); err != nil {
		t.Fatal(err)
	}
	if invalid != 0 {
		t.Fatalf("%d invalid indexes left behind", invalid)
	}
	var n int
	if err := pools[0].QueryRow(ctx, `SELECT count(*) FROM schema_migrations`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n < 4 {
		t.Fatalf("%d migrations recorded, want at least 4", n)
	}
}
