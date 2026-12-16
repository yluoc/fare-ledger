// Package projector consumes ledger.entry_posted and maintains
// balance_projection, a read model of account balances.
//
// Kafka delivery is at-least-once (see package outbox), so the projector makes
// each event take effect exactly once: in one DB transaction it records the
// entry ID in projector_applied_entries and applies the amount only if that
// insert was new. Offsets are committed to Kafka after the DB commit; a crash
// in between replays the records, and the dedup table absorbs them.
//
// Summing is order-independent, so the projection is correct even if
// duplicates arrive out of order.
package projector

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/twmb/franz-go/pkg/kgo"

	ledgerv1 "fareledger/gen/ledger/v1"
	"fareledger/internal/events"
)

type Projector struct {
	pool  *pgxpool.Pool
	codec *events.Codec
	log   *slog.Logger
}

func New(pool *pgxpool.Pool, codec *events.Codec, log *slog.Logger) *Projector {
	return &Projector{pool: pool, codec: codec, log: log}
}

// Apply applies one event. It returns false if the entry was already applied.
func (p *Projector) Apply(ctx context.Context, ev *ledgerv1.EntryPosted) (bool, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after Commit

	tag, err := tx.Exec(ctx, `
		INSERT INTO projector_applied_entries (entry_id) VALUES ($1)
		ON CONFLICT (entry_id) DO NOTHING`, ev.GetEntryId())
	if err != nil {
		return false, err
	}
	if tag.RowsAffected() == 0 {
		return false, nil // duplicate delivery
	}
	if _, err := tx.Exec(ctx, `
		INSERT INTO balance_projection (account_id, balance, entries_applied)
		VALUES ($1::text::uuid, $2, 1)
		ON CONFLICT (account_id) DO UPDATE SET
			balance         = balance_projection.balance + EXCLUDED.balance,
			entries_applied = balance_projection.entries_applied + 1,
			updated_at      = now()`,
		ev.GetAccountId(), ev.GetAmount()); err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}

// Stats counts what Run has processed.
type Stats struct {
	Applied, Duplicates int64
}

// Run consumes with cl until ctx is cancelled or a record fails. cl must be a
// group consumer created with kgo.DisableAutoCommit and kgo.BlockRebalanceOnPoll.
// onBatch, if non-nil, is called after each committed batch.
func (p *Projector) Run(ctx context.Context, cl *kgo.Client, onBatch func(Stats)) error {
	// With BlockRebalanceOnPoll, every return path must allow rebalancing,
	// or cl.Close() blocks forever trying to leave the group.
	defer cl.AllowRebalance()
	var stats Stats
	for {
		fetches := cl.PollFetches(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if errs := fetches.Errors(); len(errs) > 0 {
			var joined []error
			for _, e := range errs {
				joined = append(joined, fmt.Errorf("fetch %s/%d: %w", e.Topic, e.Partition, e.Err))
			}
			return errors.Join(joined...)
		}

		var err error
		fetches.EachRecord(func(rec *kgo.Record) {
			if err != nil {
				return
			}
			ev, derr := p.codec.Decode(rec.Value)
			if derr != nil {
				err = fmt.Errorf("decode %s/%d@%d: %w", rec.Topic, rec.Partition, rec.Offset, derr)
				return
			}
			applied, aerr := p.Apply(ctx, ev)
			if aerr != nil {
				err = fmt.Errorf("apply entry %d: %w", ev.GetEntryId(), aerr)
				return
			}
			if applied {
				stats.Applied++
			} else {
				stats.Duplicates++
			}
		})
		if err != nil {
			// Offsets for this poll are not committed: a restart reprocesses
			// them and the dedup table makes that safe.
			return err
		}
		if err := cl.CommitUncommittedOffsets(ctx); err != nil && ctx.Err() == nil {
			return fmt.Errorf("commit offsets: %w", err)
		}
		cl.AllowRebalance()
		if onBatch != nil {
			onBatch(stats)
		}
	}
}
