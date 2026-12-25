package outbox

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Republish marks every row published at or after since as unpublished, so
// the relay sends it again. Use it to fix things when a broker lost records
// it had already acknowledged. Kafka can't tell us which ones were lost, but
// the outbox still has them all. Consumers remove duplicates by entry ID, so
// sending again records that were not lost does no harm.
//
// The cost is order: a re-sent entry reaches Kafka after newer entries of
// the same account. The balance projector only adds numbers, so order does
// not matter to it. A consumer that needs per-account order must sort again
// by entry ID.
func Republish(ctx context.Context, pool *pgxpool.Pool, since time.Time) (int64, error) {
	tag, err := pool.Exec(ctx, `UPDATE outbox SET published_at = NULL
		WHERE published_at >= $1`, since)
	return tag.RowsAffected(), err
}
