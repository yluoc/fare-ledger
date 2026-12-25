// Package outbox publishes rows from the transactional outbox to Kafka. The
// outbox is a table written in the same DB transaction as the ledger entries,
// so an event is saved if and only if the entries are saved.
//
// Delivery is at-least-once: a row is marked published only after Kafka has
// acknowledged it (sent an ack). If we crash between the ack and the mark,
// the row is sent again. Consumers remove duplicates by entry_id (see
// package projector).
//
// Ordering: rows are split into NumShards shards by partition key (migration
// 0002). A worker publishes a shard only inside a transaction that holds that
// shard's advisory lock. It sends the oldest row first, and it commits the
// mark before the lock is released. So at any moment, at most one worker
// publishes a given account's events, always in outbox order. Kafka keeps
// order within one partition (records are keyed by account ID), so consumers
// get the events in that same order.
//
// We do not use row-level FOR UPDATE SKIP LOCKED, on purpose: with it, two
// workers could each take part of one account's backlog and publish it out
// of order.
package outbox

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"

	"fareledger/internal/events"
)

// NumShards must match the modulus in migration 0002_outbox_shards.sql.
const NumShards = 16

// advisoryLockClass keeps the relay's advisory locks apart from other
// advisory locks (it uses the two-int form
// pg_try_advisory_xact_lock(class, shard)).
const advisoryLockClass int32 = 0x0b0c

type Config struct {
	// TopicPrefix is added in front of the outbox topic to get the Kafka
	// topic (tests use it to keep runs apart). Usually empty.
	TopicPrefix  string
	BatchSize    int           // rows per shard per transaction; default 500
	PollInterval time.Duration // sleep time when a full pass found nothing; default 100ms

	// AfterProduce, if set, runs after Kafka acknowledged a batch and before
	// the rows are marked published. If it returns an error, the rows are not
	// marked. Tests use this to fake a crash at that moment.
	AfterProduce func() error
}

type Relay struct {
	pool  *pgxpool.Pool
	kafka *kgo.Client
	codec *events.Codec
	cfg   Config
	log   *slog.Logger
}

func New(pool *pgxpool.Pool, kafka *kgo.Client, codec *events.Codec, cfg Config, log *slog.Logger) *Relay {
	if cfg.BatchSize <= 0 {
		cfg.BatchSize = 500
	}
	if cfg.PollInterval <= 0 {
		cfg.PollInterval = 100 * time.Millisecond
	}
	return &Relay{pool: pool, kafka: kafka, codec: codec, cfg: cfg, log: log}
}

// KafkaTopic maps an outbox topic to the Kafka topic it is published on.
func (r *Relay) KafkaTopic(outboxTopic string) string { return r.cfg.TopicPrefix + outboxTopic }

// EnsureTopic creates topic if it does not exist.
func EnsureTopic(ctx context.Context, adm *kadm.Client, topic string, partitions int32, replication int16) error {
	_, err := adm.CreateTopic(ctx, partitions, replication, nil, topic)
	if err != nil && !errors.Is(err, kerr.TopicAlreadyExists) {
		return fmt.Errorf("create topic %s: %w", topic, err)
	}
	return nil
}

// Run publishes until ctx is cancelled. Several Run loops (in one process or
// in many) can share the work. A shard is claimed again for each batch.
func (r *Relay) Run(ctx context.Context) error {
	for {
		n, err := r.DrainOnce(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			r.log.ErrorContext(ctx, "relay pass failed", "err", err)
		}
		if n == 0 || err != nil {
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(r.cfg.PollInterval):
			}
		}
	}
}

// DrainOnce goes over all shards once. From each shard it can lock, it
// publishes up to one batch. It returns the number of rows published. Errors
// from single shards are joined together, and the other shards still run.
func (r *Relay) DrainOnce(ctx context.Context) (int, error) {
	total := 0
	var errs []error
	start := rand.IntN(NumShards) // so workers running together start on different shards
	for i := range NumShards {
		shard := (start + i) % NumShards
		n, err := r.publishShard(ctx, shard)
		total += n
		if err != nil {
			errs = append(errs, fmt.Errorf("shard %d: %w", shard, err))
		}
	}
	return total, errors.Join(errs...)
}

func (r *Relay) publishShard(ctx context.Context, shard int) (int, error) {
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after Commit

	var locked bool
	if err := tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock($1, $2)`,
		advisoryLockClass, int32(shard)).Scan(&locked); err != nil {
		return 0, err
	}
	if !locked {
		return 0, nil // another worker has this shard
	}

	rows, err := tx.Query(ctx, `
		SELECT id, topic, partition_key, payload
		FROM outbox
		WHERE shard = $1 AND published_at IS NULL
		ORDER BY id
		LIMIT $2`, shard, r.cfg.BatchSize)
	if err != nil {
		return 0, err
	}
	var ids []int64
	var recs []*kgo.Record
	for rows.Next() {
		var (
			id         int64
			topic, key string
			payload    []byte
		)
		if err := rows.Scan(&id, &topic, &key, &payload); err != nil {
			rows.Close()
			return 0, err
		}
		value, err := r.encode(topic, payload)
		if err != nil {
			// Fail with a clear error and leave the shard blocked. Skipping a
			// ledger event would quietly make every consumer's view of that
			// account wrong.
			rows.Close()
			return 0, fmt.Errorf("outbox row %d: %w", id, err)
		}
		ids = append(ids, id)
		recs = append(recs, &kgo.Record{
			Topic: r.KafkaTopic(topic),
			Key:   []byte(key),
			Value: value,
			Headers: []kgo.RecordHeader{
				{Key: "outbox-id", Value: []byte(strconv.FormatInt(id, 10))},
			},
		})
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if len(recs) == 0 {
		return 0, nil
	}

	// The idempotent producer keeps the order inside each partition for this
	// batch.
	if err := r.kafka.ProduceSync(ctx, recs...).FirstErr(); err != nil {
		return 0, fmt.Errorf("produce: %w", err)
	}
	if r.cfg.AfterProduce != nil {
		if err := r.cfg.AfterProduce(); err != nil {
			return 0, err
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE outbox SET published_at = now() WHERE id = ANY($1)`, ids); err != nil {
		return 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return len(ids), nil
}

func (r *Relay) encode(topic string, payload []byte) ([]byte, error) {
	switch topic {
	case events.EntryPostedTopic:
		ev, err := events.EntryPostedFromOutbox(payload)
		if err != nil {
			return nil, err
		}
		return r.codec.Encode(ev)
	default:
		return nil, fmt.Errorf("no encoder for outbox topic %q", topic)
	}
}

// Pending returns the number of unpublished rows and the age of the oldest
// one (relay lag).
func Pending(ctx context.Context, pool *pgxpool.Pool) (count int64, oldest time.Duration, err error) {
	var ageSeconds float64
	err = pool.QueryRow(ctx, `
		SELECT count(*), coalesce(extract(epoch FROM now() - min(created_at)), 0)::float8
		FROM outbox WHERE published_at IS NULL`).Scan(&count, &ageSeconds)
	return count, time.Duration(ageSeconds * float64(time.Second)), err
}
