// Command balance-projector reads ledger.entry_posted events and applies them
// to balance_projection.
package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/sr"

	"fareledger/internal/db"
	"fareledger/internal/events"
	"fareledger/internal/projector"
)

func main() {
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	if err := run(log); err != nil {
		log.Error("exit", "err", err)
		os.Exit(1)
	}
}

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func run(log *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		return errors.New("DATABASE_URL is required")
	}
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return err
	}
	defer pool.Close()
	if err := db.Migrate(ctx, pool); err != nil {
		return err
	}

	registry, err := sr.NewClient(sr.URLs(env("SCHEMA_REGISTRY_URL", "http://localhost:28081")))
	if err != nil {
		return err
	}
	codec, err := events.Register(ctx, registry, events.Subject(events.EntryPostedTopic))
	if err != nil {
		return err
	}

	cl, err := kgo.NewClient(
		kgo.SeedBrokers(strings.Split(env("KAFKA_BROKERS", "localhost:29092"), ",")...),
		kgo.ConsumerGroup(env("CONSUMER_GROUP", "balance-projector")),
		kgo.ConsumeTopics(events.EntryPostedTopic),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()),
		kgo.DisableAutoCommit(),
		kgo.BlockRebalanceOnPoll(),
	)
	if err != nil {
		return err
	}
	defer cl.Close()

	log.Info("projector started")
	var last projector.Stats
	err = projector.New(pool, codec, log).Run(ctx, cl, func(s projector.Stats) {
		if s != last {
			log.Info("projected", "applied", s.Applied, "duplicates", s.Duplicates)
			last = s
		}
	})
	log.Info("projector stopped")
	return err
}
