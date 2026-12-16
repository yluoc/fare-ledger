package outbox

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Republish marks every row published at or after since as unpublished, so
// the relay sends it again. It is the repair for a broker that lost records
// it had acknowledged: Kafka can't say which ones, but the outbox still has
// them all. Consumers deduplicate by entry ID, so re-sending records that
// weren't lost is harmless.
//
// The cost is order: a re-sent entry reaches Kafka after newer entries of
// the same account. The balance projector only sums, so it doesn't care; a
// consumer that needs per-account order must reorder by entry ID.
func Republish(ctx context.Context, pool *pgxpool.Pool, since time.Time) (int64, error) {
	tag, err := pool.Exec(ctx, `UPDATE outbox SET published_at = NULL
		WHERE published_at >= $1`, since)
	return tag.RowsAffected(), err
}
