package pricing

import (
	"context"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Snapshot is a read-only copy of all rules and promos. Readers never lock:
// on reload, the cache swaps in a whole new snapshot.
type Snapshot struct {
	rules    map[string][]Rule // per region, ordered by (effective_from, version)
	promos   map[string]Promo
	LoadedAt time.Time
}

// Rule returns the region's rule that is active at t: the last version whose
// effective_from is not after t. Versions published for a future time are
// already in the snapshot and start being used by themselves at that time.
func (s *Snapshot) Rule(region string, t time.Time) (Rule, bool) {
	rs := s.rules[region]
	for i := len(rs) - 1; i >= 0; i-- {
		if !rs[i].EffectiveFrom.After(t) {
			return rs[i], true
		}
	}
	return Rule{}, false
}

func (s *Snapshot) Promo(code string) (Promo, bool) {
	p, ok := s.promos[code]
	return p, ok
}

// Cache keeps rules and promos in memory so quoting never touches Postgres.
//
// Keeping it up to date: uses Postgres LISTEN/NOTIFY. A trigger on
// pricing_rules/promos sends NOTIFY pricing_changed, and Run reloads on every
// notification (usually a few milliseconds after the commit). Notifications
// sent while the listener is disconnected are lost, so Run also reloads after
// every reconnect and every RefreshInterval.
type Cache struct {
	pool            *pgxpool.Pool
	log             *slog.Logger
	snap            atomic.Pointer[Snapshot]
	reloads         atomic.Int64
	RefreshInterval time.Duration
}

// NewCache loads the first snapshot. Call Run to keep it fresh.
func NewCache(ctx context.Context, pool *pgxpool.Pool, log *slog.Logger) (*Cache, error) {
	c := &Cache{pool: pool, log: log, RefreshInterval: time.Minute}
	if err := c.Reload(ctx); err != nil {
		return nil, err
	}
	return c, nil
}

func (c *Cache) Snapshot() *Snapshot { return c.snap.Load() }

// Rule and Promo make Cache a RuleSource. They never touch the database.
func (c *Cache) Rule(_ context.Context, region string, t time.Time) (Rule, bool, error) {
	r, ok := c.Snapshot().Rule(region, t)
	return r, ok, nil
}

func (c *Cache) Promo(_ context.Context, code string) (Promo, bool, error) {
	p, ok := c.Snapshot().Promo(code)
	return p, ok, nil
}

// Reloads counts completed reloads (for tests and metrics).
func (c *Cache) Reloads() int64 { return c.reloads.Load() }

func (c *Cache) Reload(ctx context.Context) error {
	s, err := loadSnapshot(ctx, c.pool)
	if err != nil {
		return err
	}
	c.snap.Store(s)
	c.reloads.Add(1)
	return nil
}

// Run listens for changes until ctx is cancelled.
func (c *Cache) Run(ctx context.Context) {
	go func() {
		t := time.NewTicker(c.RefreshInterval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if err := c.Reload(ctx); err != nil && ctx.Err() == nil {
					c.log.WarnContext(ctx, "pricing periodic reload failed", "err", err)
				}
			}
		}
	}()

	backoff := 100 * time.Millisecond
	for ctx.Err() == nil {
		err := c.listen(ctx)
		if ctx.Err() != nil {
			return
		}
		c.log.WarnContext(ctx, "pricing listener disconnected; reconnecting", "err", err, "backoff", backoff)
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, 10*time.Second)
	}
}

func (c *Cache) listen(ctx context.Context) error {
	conn, err := c.pool.Acquire(ctx)
	if err != nil {
		return err
	}
	// The connection is in LISTEN mode, so it must not go back to the pool.
	defer func() {
		_ = conn.Conn().Close(context.Background())
		conn.Release()
	}()
	if _, err := conn.Exec(ctx, "LISTEN pricing_changed"); err != nil {
		return err
	}
	// Anything saved while we were not listening is loaded here.
	if err := c.Reload(ctx); err != nil {
		return err
	}
	for {
		if _, err := conn.Conn().WaitForNotification(ctx); err != nil {
			return err
		}
		if err := c.Reload(ctx); err != nil {
			return err
		}
	}
}
