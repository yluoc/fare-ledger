// Command outbox-relay publishes the ledger outbox to Kafka.
package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/sr"

	"fareledger/internal/db"
	"fareledger/internal/events"
	"fareledger/internal/outbox"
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
	workers, err := strconv.Atoi(env("RELAY_WORKERS", "4"))
	if err != nil || workers < 1 {
		return errors.New("RELAY_WORKERS must be a positive integer")
	}
	partitions, err := strconv.Atoi(env("TOPIC_PARTITIONS", "12"))
	if err != nil || partitions < 1 {
		return errors.New("TOPIC_PARTITIONS must be a positive integer")
	}

	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return err
	}
	defer pool.Close()
	if err := db.Migrate(ctx, pool); err != nil {
		return err
	}
	// outbox-relay republish -since 15m: send records again after Kafka lost some.
	if len(os.Args) > 1 && os.Args[1] == "republish" {
		fs := flag.NewFlagSet("republish", flag.ExitOnError)
		since := fs.Duration("since", 0, "re-send rows published within this window (required)")
		_ = fs.Parse(os.Args[2:])
		if *since <= 0 {
			return errors.New("republish: -since is required")
		}
		n, err := outbox.Republish(ctx, pool, time.Now().Add(-*since))
		if err == nil {
			log.Info("outbox rows marked for re-sending", "rows", n, "since", *since)
		}
		return err
	}

	kafka, err := kgo.NewClient(
		kgo.SeedBrokers(strings.Split(env("KAFKA_BROKERS", "localhost:29092"), ",")...),
		kgo.RequiredAcks(kgo.AllISRAcks()), // with the default idempotent producer
	)
	if err != nil {
		return err
	}
	defer kafka.Close()
	if err := outbox.EnsureTopic(ctx, kadm.NewClient(kafka), events.EntryPostedTopic, int32(partitions), 1); err != nil {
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
	log.Info("schema registered", "subject", events.Subject(events.EntryPostedTopic), "id", codec.SchemaID)

	relay := outbox.New(pool, kafka, codec, outbox.Config{}, log)

	go func() { // lag log; becomes a Prometheus gauge in Project 3
		t := time.NewTicker(10 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				n, age, err := outbox.Pending(ctx, pool)
				if err == nil {
					log.Info("outbox lag", "pending", n, "oldest_seconds", age.Seconds())
				}
			}
		}
	}()

	log.Info("relay started", "workers", workers)
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = relay.Run(ctx)
		}()
	}
	wg.Wait()
	log.Info("relay stopped")
	return nil
}
