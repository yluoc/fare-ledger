package pricing

// Integration tests: they need DATABASE_URL and REDIS_ADDR, and are skipped
// if those are not set. Each test uses its own region and Redis key prefix.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"fareledger/internal/db"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

func setup(t *testing.T) (*pgxpool.Pool, *redis.Client, string) {
	t.Helper()
	dsn, raddr := os.Getenv("DATABASE_URL"), os.Getenv("REDIS_ADDR")
	if dsn == "" || raddr == "" {
		t.Skip("DATABASE_URL and REDIS_ADDR are required")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	rdb := redis.NewClient(&redis.Options{Addr: raddr})
	t.Cleanup(func() { _ = rdb.Close() })
	region := fmt.Sprintf("t%d-%d", time.Now().UnixNano()%1e9, rand.IntN(1e6))
	return pool, rdb, region
}

func publish(t *testing.T, pool *pgxpool.Pool, r Rule) Rule {
	t.Helper()
	out, err := PublishRule(context.Background(), pool, r)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func rule(region string, base int64) Rule {
	r := testRule
	r.Region, r.BaseFare = region, base
	return r
}

// A published rule reaches a running cache through LISTEN/NOTIFY, without
// waiting for the periodic refresh (set to an hour here).
func TestCacheReloadsOnNotify(t *testing.T) {
	pool, _, region := setup(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c, err := NewCache(ctx, pool, quiet)
	if err != nil {
		t.Fatal(err)
	}
	c.RefreshInterval = time.Hour
	go c.Run(ctx)

	waitFor := func(version int32) time.Duration {
		start := time.Now()
		for time.Since(start) < 5*time.Second {
			if r, ok := c.Snapshot().Rule(region, time.Now()); ok && r.Version == version {
				return time.Since(start)
			}
			time.Sleep(2 * time.Millisecond)
		}
		t.Fatalf("cache never saw version %d", version)
		return 0
	}
	time.Sleep(100 * time.Millisecond) // let the listener connect; its first reload covers any race
	publish(t, pool, rule(region, 100))
	d1 := waitFor(1)
	publish(t, pool, rule(region, 200))
	d2 := waitFor(2)
	if r, _ := c.Snapshot().Rule(region, time.Now()); r.BaseFare != 200 {
		t.Fatalf("base fare %d, want 200", r.BaseFare)
	}
	t.Logf("publish -> cache visible: %v, %v", d1, d2)
}

// A version published for the future is ignored until its time, then used
// without any reload.
func TestFutureRuleSwitchesOnTime(t *testing.T) {
	pool, _, region := setup(t)
	v1 := publish(t, pool, rule(region, 100))
	now := v1.EffectiveFrom.Add(time.Second) // DB clock, not ours
	future := rule(region, 999)
	future.EffectiveFrom = now.Add(time.Hour)
	publish(t, pool, future)

	c, err := NewCache(context.Background(), pool, quiet)
	if err != nil {
		t.Fatal(err)
	}
	if r, _ := c.Snapshot().Rule(region, now); r.Version != 1 {
		t.Fatalf("now: version %d, want 1", r.Version)
	}
	if r, _ := c.Snapshot().Rule(region, now.Add(2*time.Hour)); r.Version != 2 {
		t.Fatalf("later: version %d, want 2", r.Version)
	}
	if _, ok := c.Snapshot().Rule(region, v1.EffectiveFrom.Add(-time.Second)); ok {
		t.Fatal("a rule was in force before any was published")
	}
}

func TestConcurrentPublishGetsDistinctVersions(t *testing.T) {
	pool, _, region := setup(t)
	var mu sync.Mutex
	seen := map[int32]bool{}
	var wg sync.WaitGroup
	for i := range 5 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, err := PublishRule(context.Background(), pool, rule(region, int64(i)))
			if err != nil {
				t.Error(err)
				return
			}
			mu.Lock()
			seen[r.Version] = true
			mu.Unlock()
		}()
	}
	wg.Wait()
	for v := int32(1); v <= 5; v++ {
		if !seen[v] {
			t.Fatalf("versions %v, want 1..5", seen)
		}
	}
}

func TestQuoteSurgeAndExpiry(t *testing.T) {
	pool, rdb, region := setup(t)
	ctx := context.Background()
	publish(t, pool, rule(region, 250))
	c, err := NewCache(ctx, pool, quiet)
	if err != nil {
		t.Fatal(err)
	}
	q := NewQuoter(c, rdb, quiet)
	q.KeyPrefix = region + ":"
	q.QuoteTTL = 500 * time.Millisecond

	if err := q.SetSurge(ctx, region, 50000, time.Minute); err != nil {
		t.Fatal(err)
	}
	quote, err := q.Quote(ctx, QuoteRequest{Region: region, DistanceMeters: 5250, DurationSeconds: 900, RiderID: "r1"})
	if err != nil {
		t.Fatal(err)
	}
	if quote.Price.SurgeBps != 30000 {
		t.Fatalf("surge %d, want clamped to 30000", quote.Price.SurgeBps)
	}
	got, err := q.Get(ctx, quote.ID)
	if err != nil || got.Price != quote.Price || got.RuleVersion != 1 {
		t.Fatalf("stored quote %+v, err %v", got, err)
	}
	time.Sleep(700 * time.Millisecond)
	if _, err := q.Get(ctx, quote.ID); !errors.Is(err, ErrQuoteNotFound) {
		t.Fatalf("expired quote: got %v", err)
	}

	if _, err := q.Quote(ctx, QuoteRequest{Region: region + "x", RiderID: "r1"}); !errors.Is(err, ErrNoRule) {
		t.Fatalf("unknown region: %v", err)
	}
	if _, err := q.Quote(ctx, QuoteRequest{Region: region, RiderID: "r1", PromoCode: "NOPE"}); !errors.Is(err, ErrPromoInvalid) {
		t.Fatalf("unknown promo: %v", err)
	}
}

// With Redis unreachable, surge falls back to 1.0x instead of failing.
func TestSurgeFailsOpen(t *testing.T) {
	dead := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1", DialTimeout: 100 * time.Millisecond, MaxRetries: -1})
	defer dead.Close()
	q := NewQuoter(nil, dead, quiet)
	if got := q.surge(context.Background(), "nyc"); got != OneX {
		t.Fatalf("surge with Redis down = %d, want %d", got, OneX)
	}
}

// The source without a cache (used only to measure the cache) must give the
// same answers.
func TestDBSourceMatchesCache(t *testing.T) {
	pool, _, region := setup(t)
	ctx := context.Background()
	v1 := publish(t, pool, rule(region, 100))
	future := rule(region, 999)
	future.EffectiveFrom = v1.EffectiveFrom.Add(time.Hour)
	publish(t, pool, future)
	c, err := NewCache(ctx, pool, quiet)
	if err != nil {
		t.Fatal(err)
	}
	db := DBSource{Pool: pool}
	for _, at := range []time.Time{v1.EffectiveFrom.Add(-time.Second), v1.EffectiveFrom.Add(time.Second), v1.EffectiveFrom.Add(2 * time.Hour)} {
		cr, cok, _ := c.Rule(ctx, region, at)
		dr, dok, err := db.Rule(ctx, region, at)
		if err != nil || cok != dok || cr.Version != dr.Version || !cr.EffectiveFrom.Equal(dr.EffectiveFrom) {
			t.Fatalf("at %v: cache (%v, v%d) db (%v, v%d) err %v", at, cok, cr.Version, dok, dr.Version, err)
		}
	}
}
