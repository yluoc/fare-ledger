// Package db runs the SQL migrations that are embedded in the binary.
package db

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed migrations/*.sql
var migrations embed.FS

// advisoryLockID makes migrators run one at a time when several start
// together (several test packages, or several replicas starting at once).
const advisoryLockID int64 = 0x1ed6e7

// Migrate runs every migration that is not yet listed in schema_migrations,
// in file-name order, each one in its own transaction.
func Migrate(ctx context.Context, pool *pgxpool.Pool) error {
	return MigrateTo(ctx, pool, "")
}

// MigrateTo is Migrate, but it stops after the migration whose file name
// starts with upTo (e.g. "0003"). Empty means run all. Benchmarks use it to
// measure a schema before a tuning migration is applied.
func MigrateTo(ctx context.Context, pool *pgxpool.Pool, upTo string) error {
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()

	if err := lock(ctx, conn.Conn()); err != nil {
		return fmt.Errorf("take migration lock: %w", err)
	}
	defer conn.Exec(context.Background(), `SELECT pg_advisory_unlock($1)`, advisoryLockID) //nolint:errcheck

	if _, err := conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		version    text PRIMARY KEY,
		applied_at timestamptz NOT NULL DEFAULT now())`); err != nil {
		return err
	}

	names, err := fs.Glob(migrations, "migrations/*.sql")
	if err != nil {
		return err
	}
	sort.Strings(names)

	for _, name := range names {
		version := path.Base(name)
		var applied bool
		if err := conn.QueryRow(ctx,
			`SELECT EXISTS (SELECT 1 FROM schema_migrations WHERE version = $1)`, version,
		).Scan(&applied); err != nil {
			return err
		}
		if upTo != "" && version > upTo && !strings.HasPrefix(version, upTo) {
			break
		}
		if applied {
			continue
		}
		body, err := migrations.ReadFile(name)
		if err != nil {
			return err
		}
		if strings.HasPrefix(string(body), noTxMarker) {
			if err := applyNoTx(ctx, conn.Conn(), version, string(body)); err != nil {
				return err
			}
			continue
		}
		tx, err := conn.Begin(ctx)
		if err != nil {
			return err
		}
		// No arguments, so pgx uses the simple protocol, and files with many statements work.
		if _, err := tx.Exec(ctx, string(body)); err != nil {
			_ = tx.Rollback(ctx)
			return fmt.Errorf("migration %s: %w", version, err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO schema_migrations (version) VALUES ($1)`, version); err != nil {
			_ = tx.Rollback(ctx)
			return err
		}
		if err := tx.Commit(ctx); err != nil {
			return fmt.Errorf("migration %s: %w", version, err)
		}
	}
	return nil
}

// lock takes the migration lock by calling pg_try_advisory_lock again and
// again, instead of waiting inside pg_advisory_lock. A statement that is
// waiting keeps its snapshot open. CREATE INDEX CONCURRENTLY (run by the lock
// holder) waits until every older snapshot is gone. So the holder and the
// waiter would wait for each other, until Postgres cancels one of them as a
// deadlock (TestConcurrentMigratorsOnEmptyDatabase). Between tries, a waiter
// holds no snapshot.
func lock(ctx context.Context, conn *pgx.Conn) error {
	for {
		var got bool
		if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock($1)`, advisoryLockID).Scan(&got); err != nil {
			return err
		}
		if got {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// noTxMarker on a migration's first line makes it run outside a transaction,
// one statement at a time. We need this for CREATE INDEX CONCURRENTLY: it
// builds an index without blocking writes, but it cannot run in a
// transaction. Such migrations must be idempotent (IF [NOT] EXISTS): if one
// fails halfway, we just run it again. Statements are split at lines that end
// in ";", so they must not contain function bodies.
const noTxMarker = "-- migrate:no-transaction"

func applyNoTx(ctx context.Context, conn *pgx.Conn, version, body string) error {
	// A failed concurrent build leaves an INVALID index, and IF NOT EXISTS
	// would then skip it forever. So we refuse to run (or record) the
	// migration while such an index exists. The operator drops it, and the
	// migration builds it again.
	if err := noInvalidIndexes(ctx, conn, version); err != nil {
		return err
	}
	var stmt strings.Builder
	for _, line := range strings.Split(body, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "--") || trimmed == "" {
			continue
		}
		stmt.WriteString(line)
		stmt.WriteString("\n")
		if strings.HasSuffix(trimmed, ";") {
			if _, err := conn.Exec(ctx, stmt.String()); err != nil {
				return fmt.Errorf("migration %s: %w", version, err)
			}
			stmt.Reset()
		}
	}
	if strings.TrimSpace(stmt.String()) != "" {
		return fmt.Errorf("migration %s: trailing statement without ';'", version)
	}
	if err := noInvalidIndexes(ctx, conn, version); err != nil {
		return err
	}
	_, err := conn.Exec(ctx, `INSERT INTO schema_migrations (version) VALUES ($1)`, version)
	return err
}

func noInvalidIndexes(ctx context.Context, conn *pgx.Conn, version string) error {
	var names []string
	if err := conn.QueryRow(ctx, `SELECT coalesce(array_agg(indexrelid::regclass::text), '{}')
		FROM pg_index WHERE NOT indisvalid`).Scan(&names); err != nil {
		return err
	}
	if len(names) > 0 {
		return fmt.Errorf("migration %s: invalid indexes %v (left by a failed concurrent build); DROP INDEX them and restart", version, names)
	}
	return nil
}
