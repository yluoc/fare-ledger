package pricing

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/redis/go-redis/v9"
)

// Quote is a priced trip. Its price is fixed for QuoteTTL. It is stored in
// Redis only: it lives a short time, is read once or twice, and if it is
// lost the rider just asks for a new quote.
type Quote struct {
	ID              string    `json:"id"`
	Region          string    `json:"region"`
	RuleVersion     int32     `json:"rule_version"`
	CommissionBps   int32     `json:"commission_bps"`
	Currency        string    `json:"currency"`
	RiderID         string    `json:"rider_id"`
	DistanceMeters  int64     `json:"distance_meters"`
	DurationSeconds int64     `json:"duration_seconds"`
	PromoCode       string    `json:"promo_code,omitempty"`
	Price           Price     `json:"price"`
	ExpiresAt       time.Time `json:"expires_at"`
}

type QuoteRequest struct {
	Region          string
	DistanceMeters  int64
	DurationSeconds int64
	RiderID         string
	PromoCode       string
}

// RuleSource supplies rules and promos to the quoter.
type RuleSource interface {
	Rule(ctx context.Context, region string, t time.Time) (Rule, bool, error)
	Promo(ctx context.Context, code string) (Promo, bool, error)
}

// Quoter prices trips from a rule source (normally the in-process Cache)
// plus live surge, and stores quotes.
type Quoter struct {
	rules    RuleSource
	rdb      redis.UniversalClient
	log      *slog.Logger
	QuoteTTL time.Duration
	// KeyPrefix is put in front of all Redis keys (tests use it). Keys:
	//   surge:<region>  surge in basis points, written by the demand pipeline
	//                   with a TTL, so it goes back to 1.0x if the writer stops
	//   quote:<id>      JSON quote, TTL QuoteTTL
	KeyPrefix string
	Now       func() time.Time
}

func NewQuoter(rules RuleSource, rdb redis.UniversalClient, log *slog.Logger) *Quoter {
	return &Quoter{rules: rules, rdb: rdb, log: log, QuoteTTL: 2 * time.Minute, Now: time.Now}
}

func (q *Quoter) surgeKey(region string) string { return q.KeyPrefix + "surge:" + region }
func (q *Quoter) quoteKey(id string) string     { return q.KeyPrefix + "quote:" + id }

// SetSurge publishes a region's surge multiplier for ttl.
func (q *Quoter) SetSurge(ctx context.Context, region string, bps int32, ttl time.Duration) error {
	return q.rdb.Set(ctx, q.surgeKey(region), bps, ttl).Err()
}

// surge reads the region's multiplier. It fails open to 1.0x: if Redis is
// down we keep quoting at base prices (and lose surge revenue) instead of
// stopping rides. The failure is logged so alerts can fire.
func (q *Quoter) surge(ctx context.Context, region string) int32 {
	v, err := q.rdb.Get(ctx, q.surgeKey(region)).Result()
	if errors.Is(err, redis.Nil) {
		return OneX
	}
	if err != nil {
		q.log.WarnContext(ctx, "surge lookup failed; pricing at 1.0x", "region", region, "err", err)
		return OneX
	}
	bps, err := strconv.ParseInt(v, 10, 32)
	if err != nil {
		q.log.WarnContext(ctx, "bad surge value; pricing at 1.0x", "region", region, "value", v)
		return OneX
	}
	return int32(bps)
}

func (q *Quoter) Quote(ctx context.Context, req QuoteRequest) (*Quote, error) {
	if req.RiderID == "" {
		return nil, fmt.Errorf("%w: rider_id is required", ErrInvalid)
	}
	now := q.Now()
	rule, ok, err := q.rules.Rule(ctx, req.Region, now)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("%w: %q", ErrNoRule, req.Region)
	}
	var promo *Promo
	if req.PromoCode != "" {
		p, ok, err := q.rules.Promo(ctx, req.PromoCode)
		if err != nil {
			return nil, err
		}
		if !ok || !p.ValidAt(now, rule.Currency) {
			return nil, fmt.Errorf("%w: %q", ErrPromoInvalid, req.PromoCode)
		}
		promo = &p
	}
	price, err := Compute(rule, req.DistanceMeters, req.DurationSeconds, q.surge(ctx, req.Region), promo)
	if err != nil {
		return nil, err
	}

	var idb [16]byte
	_, _ = rand.Read(idb[:])
	quote := &Quote{
		ID:              "q_" + hex.EncodeToString(idb[:]),
		Region:          rule.Region,
		RuleVersion:     rule.Version,
		CommissionBps:   rule.CommissionBps,
		Currency:        rule.Currency,
		RiderID:         req.RiderID,
		DistanceMeters:  req.DistanceMeters,
		DurationSeconds: req.DurationSeconds,
		PromoCode:       req.PromoCode,
		Price:           price,
		ExpiresAt:       now.Add(q.QuoteTTL),
	}
	b, err := json.Marshal(quote)
	if err != nil {
		return nil, err
	}
	// Unlike surge, a quote that cannot be stored is an error: the rider
	// could not book it.
	if err := q.rdb.Set(ctx, q.quoteKey(quote.ID), b, q.QuoteTTL).Err(); err != nil {
		return nil, fmt.Errorf("store quote: %w", err)
	}
	return quote, nil
}

// Get returns a stored, unexpired quote.
func (q *Quoter) Get(ctx context.Context, id string) (*Quote, error) {
	b, err := q.rdb.Get(ctx, q.quoteKey(id)).Bytes()
	if errors.Is(err, redis.Nil) {
		return nil, ErrQuoteNotFound
	}
	if err != nil {
		return nil, err
	}
	var quote Quote
	if err := json.Unmarshal(b, &quote); err != nil {
		return nil, fmt.Errorf("decode quote %s: %w", id, err)
	}
	return &quote, nil
}
