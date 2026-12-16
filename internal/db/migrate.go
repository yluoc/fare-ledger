// Package db applies the embedded SQL migrations.
package db

import (
	"context"
	"embed"
	"fmt"
	"io/fs"
	"path"
	"sort"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed migrations/*.sql
var migrations embed.FS

// advisoryLockID serialises concurrent migrators (several test packages, or
// several replicas starting at once).
const advisoryLockID int64 = 0x1ed6e7

// Migrate applies every migration not yet recorded in schema_migrations, in
// file-name order, each in its own transaction.
func Migrate(ctx context.Context, pool *pgxpool.Pool) error {
	return MigrateTo(ctx, pool, "")
}

// MigrateTo is Migrate stopping after the migration whose file name starts
// with upTo (e.g. "0003"); empty means all. Benchmarks use it to measure a
// schema before a tuning migration.
func MigrateTo(ctx context.Context, pool *pgxpool.Pool, upTo string) error {
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()

	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock($1)`, advisoryLockID); err != nil {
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
		// No arguments, so pgx uses the simple protocol and multi-statement files work.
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

// noTxMarker on a migration's first line runs it outside a transaction, one
// statement at a time. Needed for CREATE INDEX CONCURRENTLY, which builds an
// index without blocking writes but cannot run in a transaction. Such
// migrations must be idempotent (IF [NOT] EXISTS): if one fails halfway it is
// simply re-run. Statements are split on lines ending in ";", so they must
// not contain function bodies.
const noTxMarker = "-- migrate:no-transaction"

func applyNoTx(ctx context.Context, conn *pgx.Conn, version, body string) error {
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
	_, err := conn.Exec(ctx, `INSERT INTO schema_migrations (version) VALUES ($1)`, version)
	return err
}
