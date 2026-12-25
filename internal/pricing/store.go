package pricing

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

var regionRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)

const ruleColumns = `region, version, currency, base_fare, per_km, per_minute, minimum_fare,
	booking_fee, max_surge_bps, commission_bps, effective_from`

// PublishRule stores r as the region's next version and returns it as stored.
// A zero EffectiveFrom means now.
func PublishRule(ctx context.Context, pool *pgxpool.Pool, r Rule) (Rule, error) {
	if !regionRE.MatchString(r.Region) {
		return Rule{}, fmt.Errorf("%w: region must match %s", ErrInvalid, regionRE)
	}
	var effective *time.Time
	if !r.EffectiveFrom.IsZero() {
		effective = &r.EffectiveFrom
	}
	// Two publishes at the same time can pick the same next version. The one
	// that comes second fails on the primary key and retries with the next
	// version.
	for attempt := 0; ; attempt++ {
		var out Rule
		err := pool.QueryRow(ctx, `
			INSERT INTO pricing_rules (`+ruleColumns+`)
			SELECT $1, coalesce(max(version), 0) + 1, $2, $3, $4, $5, $6, $7, $8, $9,
			       coalesce($10::timestamptz, now())
			FROM pricing_rules WHERE region = $1
			RETURNING `+ruleColumns,
			r.Region, r.Currency, r.BaseFare, r.PerKm, r.PerMinute, r.MinimumFare,
			r.BookingFee, r.MaxSurgeBps, r.CommissionBps, effective,
		).Scan(ruleDest(&out)...)
		var pgErr *pgconn.PgError
		switch {
		case err == nil:
			return out, nil
		case errors.As(err, &pgErr) && pgErr.Code == "23505" && attempt < 5:
			continue
		case errors.As(err, &pgErr) && pgErr.Code == "23514":
			return Rule{}, fmt.Errorf("%w: %s", ErrInvalid, pgErr.ConstraintName)
		default:
			return Rule{}, err
		}
	}
}

func ruleDest(r *Rule) []any {
	return []any{&r.Region, &r.Version, &r.Currency, &r.BaseFare, &r.PerKm, &r.PerMinute,
		&r.MinimumFare, &r.BookingFee, &r.MaxSurgeBps, &r.CommissionBps, &r.EffectiveFrom}
}

// CreatePromo stores a promo code (admin/test helper; no public API yet).
func CreatePromo(ctx context.Context, pool *pgxpool.Pool, p Promo) error {
	_, err := pool.Exec(ctx, `
		INSERT INTO promos (code, percent_off_bps, max_discount, currency, valid_from, valid_until)
		VALUES ($1, $2, $3, $4, $5, $6)`,
		p.Code, p.PercentOffBps, p.MaxDiscount, p.Currency, p.ValidFrom, p.ValidUntil)
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && (pgErr.Code == "23514" || pgErr.Code == "23505") {
		return fmt.Errorf("%w: %s", ErrInvalid, pgErr.Message)
	}
	return err
}

func loadSnapshot(ctx context.Context, pool *pgxpool.Pool) (*Snapshot, error) {
	s := &Snapshot{rules: map[string][]Rule{}, promos: map[string]Promo{}, LoadedAt: time.Now()}
	rows, err := pool.Query(ctx, `SELECT `+ruleColumns+` FROM pricing_rules
		ORDER BY region, effective_from, version`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var r Rule
		if err := rows.Scan(ruleDest(&r)...); err != nil {
			rows.Close()
			return nil, err
		}
		s.rules[r.Region] = append(s.rules[r.Region], r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	rows, err = pool.Query(ctx, `SELECT code, percent_off_bps, max_discount, currency,
		valid_from, valid_until FROM promos`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var p Promo
		if err := rows.Scan(&p.Code, &p.PercentOffBps, &p.MaxDiscount, &p.Currency,
			&p.ValidFrom, &p.ValidUntil); err != nil {
			return nil, err
		}
		s.promos[p.Code] = p
	}
	return s, rows.Err()
}

// DBSource reads rules and promos from Postgres on every call. It exists to
// measure what the in-process cache saves (PRICING_CACHE=off in fared).
type DBSource struct{ Pool *pgxpool.Pool }

func (d DBSource) Rule(ctx context.Context, region string, t time.Time) (Rule, bool, error) {
	var r Rule
	err := d.Pool.QueryRow(ctx, `SELECT `+ruleColumns+` FROM pricing_rules
		WHERE region = $1 AND effective_from <= $2
		ORDER BY effective_from DESC, version DESC LIMIT 1`, region, t).Scan(ruleDest(&r)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return Rule{}, false, nil
	}
	return r, err == nil, err
}

func (d DBSource) Promo(ctx context.Context, code string) (Promo, bool, error) {
	var p Promo
	err := d.Pool.QueryRow(ctx, `SELECT code, percent_off_bps, max_discount, currency, valid_from, valid_until
		FROM promos WHERE code = $1`, code).Scan(&p.Code, &p.PercentOffBps, &p.MaxDiscount, &p.Currency,
		&p.ValidFrom, &p.ValidUntil)
	if errors.Is(err, pgx.ErrNoRows) {
		return Promo{}, false, nil
	}
	return p, err == nil, err
}
