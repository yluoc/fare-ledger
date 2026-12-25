// Command ledger-maint runs regular ledger maintenance: it keeps balance
// checkpoints of busy accounts up to date. So a balance read only needs to
// sum the few entries after the last checkpoint, no matter how much history
// an account has.
package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"fareledger/internal/db"
	"fareledger/internal/ledger"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	if err := run(log); err != nil {
		log.Error("exit", "err", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		return errors.New("DATABASE_URL is required")
	}
	interval, err := time.ParseDuration(envOr("CHECKPOINT_INTERVAL", "30s"))
	if err != nil {
		return err
	}
	minNew, err := strconv.ParseInt(envOr("CHECKPOINT_MIN_NEW_ENTRIES", "500"), 10, 64)
	if err != nil {
		return err
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return err
	}
	defer pool.Close()
	if err := db.Migrate(ctx, pool); err != nil {
		return err
	}
	l := ledger.New(pool)
	log.Info("ledger-maint started", "interval", interval, "min_new_entries", minNew)
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		start := time.Now()
		n, err := l.RefreshHotCheckpoints(ctx, minNew)
		if err != nil && ctx.Err() == nil {
			log.Error("checkpoint refresh failed", "err", err)
		} else if n > 0 {
			log.Info("checkpoints refreshed", "accounts", n, "ms", time.Since(start).Milliseconds())
		}
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
		}
	}
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}
