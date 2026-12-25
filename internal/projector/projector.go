// Package projector reads ledger.entry_posted events and keeps
// balance_projection up to date. balance_projection is a read model of
// account balances (a copy of the data, shaped for fast reads).
//
// Kafka delivery is at-least-once (see package outbox): the same event can
// come more than once. So the projector makes each event count exactly once.
// For each poll, in one DB transaction, it saves the entry IDs in
// projector_applied_entries, and adds the amounts only for IDs that were new.
// Offsets are committed to Kafka after the DB commit. If we crash between
// the two, the records are read again, and the dedup table ignores them.
//
// A sum does not depend on order, so the projection is correct even if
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

// ApplyBatch applies a batch of events in one transaction. It returns how
// many were new and how many were duplicates. We use one transaction per
// poll, not per event: with synchronous replication every commit waits for
// the standby. With a commit per event, the projector could do only a few
// hundred entries/s, far slower than the ledger (docs/chaos.md).
func (p *Projector) ApplyBatch(ctx context.Context, evs []*ledgerv1.EntryPosted) (applied, dups int64, err error) {
	// Remove duplicates inside the batch first. Then the SQL below only has
	// to remove duplicates of earlier batches.
	seen := make(map[int64]bool, len(evs))
	var ids, amounts []int64
	var accounts []string
	for _, ev := range evs {
		if seen[ev.GetEntryId()] {
			dups++
			continue
		}
		seen[ev.GetEntryId()] = true
		ids = append(ids, ev.GetEntryId())
		accounts = append(accounts, ev.GetAccountId())
		amounts = append(amounts, ev.GetAmount())
	}
	if len(ids) == 0 {
		return 0, dups, nil
	}
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return 0, 0, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after Commit

	// Only entries whose ID was saved for the first time are added to
	// balances. Upserts run in account order, so two projectors that touch
	// the same accounts can't deadlock.
	var n int64
	err = tx.QueryRow(ctx, `
		WITH ev AS (
			SELECT * FROM unnest($1::bigint[], $2::text[]::uuid[], $3::bigint[]) AS e(entry_id, account_id, amount)
		), new AS (
			INSERT INTO projector_applied_entries (entry_id)
			SELECT entry_id FROM ev
			ON CONFLICT (entry_id) DO NOTHING
			RETURNING entry_id
		), agg AS (
			SELECT ev.account_id, sum(ev.amount)::bigint AS amount, count(*) AS n
			FROM ev JOIN new USING (entry_id)
			GROUP BY ev.account_id
		), up AS (
			INSERT INTO balance_projection (account_id, balance, entries_applied)
			SELECT account_id, amount, n FROM agg ORDER BY account_id
			ON CONFLICT (account_id) DO UPDATE SET
				balance         = balance_projection.balance + EXCLUDED.balance,
				entries_applied = balance_projection.entries_applied + EXCLUDED.entries_applied,
				updated_at      = now()
		)
		SELECT count(*) FROM new`, ids, accounts, amounts).Scan(&n)
	if err != nil {
		return 0, 0, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, 0, err
	}
	return n, dups + int64(len(ids)) - n, nil
}

// Stats counts what Run has processed.
type Stats struct {
	Applied, Duplicates int64
	// DataLoss counts partitions where the broker reported lost records.
	DataLoss int64
}

// Run reads records with cl until ctx is cancelled or a record fails. cl must
// be a group consumer created with kgo.DisableAutoCommit and kgo.BlockRebalanceOnPoll.
// onBatch, if not nil, is called after each committed batch.
func (p *Projector) Run(ctx context.Context, cl *kgo.Client, onBatch func(Stats)) error {
	// With BlockRebalanceOnPoll, every way of returning must allow
	// rebalancing. If not, cl.Close() waits forever trying to leave the group.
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
				// Data loss means the broker lost records it had acknowledged
				// (we saw this in M5 with Redpanda's write caching). The client
				// has already reset to the new end of the log, and the records
				// after it are new ones we must still apply. If we stopped
				// here, it would crash-loop on the same offset forever. The
				// lost records can't be read again from Kafka. The fix is to
				// publish them again from the outbox (`outbox-relay
				// republish`), and dedup ignores the ones that were not lost.
				// That is why we log at ERROR: a person (operator) must act.
				var loss *kgo.ErrDataLoss
				if errors.As(e.Err, &loss) {
					stats.DataLoss++
					p.log.ErrorContext(ctx, "kafka lost acknowledged records; re-publish from the outbox",
						"topic", loss.Topic, "partition", loss.Partition,
						"consumed_to", loss.ConsumedTo, "reset_to", loss.ResetTo)
					continue
				}
				joined = append(joined, fmt.Errorf("fetch %s/%d: %w", e.Topic, e.Partition, e.Err))
			}
			if len(joined) > 0 {
				return errors.Join(joined...)
			}
		}

		var err error
		var batch []*ledgerv1.EntryPosted
		fetches.EachRecord(func(rec *kgo.Record) {
			if err != nil {
				return
			}
			ev, derr := p.codec.Decode(rec.Value)
			if derr != nil {
				err = fmt.Errorf("decode %s/%d@%d: %w", rec.Topic, rec.Partition, rec.Offset, derr)
				return
			}
			batch = append(batch, ev)
		})
		if err == nil && len(batch) > 0 {
			applied, dups, aerr := p.ApplyBatch(ctx, batch)
			if aerr != nil {
				err = fmt.Errorf("apply %d entries: %w", len(batch), aerr)
			}
			stats.Applied += applied
			stats.Duplicates += dups
		}
		if err != nil {
			// Offsets for this poll are not committed. After a restart they are
			// processed again, and the dedup table makes that safe.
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
