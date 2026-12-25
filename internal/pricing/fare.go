// Package pricing computes trip fares from versioned rules.
//
// All money is int64 minor units (cents). Every division rounds half up, at
// a fixed step in the calculation, so the same inputs always give the same
// cents. Rates like surge and commission are in basis points
// (1 bp = 0.01%, so 10000 bp = 1.0x or 100%).
package pricing

import (
	"errors"
	"fmt"
	"time"
)

var (
	ErrInvalid       = errors.New("invalid pricing input")
	ErrNoRule        = errors.New("no pricing rule for region")
	ErrPromoInvalid  = errors.New("promo code not valid")
	ErrQuoteNotFound = errors.New("quote not found or expired")
)

const (
	OneX         int32 = 10000 // surge multiplier 1.0x in basis points
	MaxDistanceM       = 2_000_000
	MaxDurationS       = 24 * 3600
)

type Rule struct {
	Region        string    `json:"region"`
	Version       int32     `json:"version"`
	Currency      string    `json:"currency"`
	BaseFare      int64     `json:"base_fare"`
	PerKm         int64     `json:"per_km"`
	PerMinute     int64     `json:"per_minute"`
	MinimumFare   int64     `json:"minimum_fare"`
	BookingFee    int64     `json:"booking_fee"`
	MaxSurgeBps   int32     `json:"max_surge_bps"`
	CommissionBps int32     `json:"commission_bps"`
	EffectiveFrom time.Time `json:"effective_from"`
}

type Promo struct {
	Code          string
	PercentOffBps int32
	MaxDiscount   int64
	Currency      string
	ValidFrom     time.Time
	ValidUntil    time.Time
}

func (p Promo) ValidAt(t time.Time, currency string) bool {
	return p.Currency == currency && !t.Before(p.ValidFrom) && t.Before(p.ValidUntil)
}

type Breakdown struct {
	BaseFare      int64 `json:"base_fare"`
	DistanceFare  int64 `json:"distance_fare"`
	TimeFare      int64 `json:"time_fare"`
	SurgeAmount   int64 `json:"surge_amount"`
	BookingFee    int64 `json:"booking_fee"`
	MinimumAdjust int64 `json:"minimum_fare_adjustment"`
}

type Price struct {
	Breakdown Breakdown `json:"breakdown"`
	SurgeBps  int32     `json:"surge_bps"`
	Fare      int64     `json:"fare"`     // gross
	Discount  int64     `json:"discount"` // from promo
	Total     int64     `json:"total"`    // rider pays
}

// divRound divides non-negative n by positive d, rounding half up.
func divRound(n, d int64) int64 { return (n + d/2) / d }

// ClampSurge limits a surge multiplier to [1.0x, rule max].
func ClampSurge(bps, max int32) int32 {
	if bps < OneX {
		return OneX
	}
	if bps > max {
		return max
	}
	return bps
}

// Compute prices a trip:
//
//	metered  = base + per_km·km + per_minute·min   (each part rounded)
//	surged   = metered · surge                     (rounded)
//	fare     = max(surged + booking_fee, minimum_fare)
//	discount = min(floor(fare · percent_off), max_discount)
//	total    = fare - discount
//
// The booking fee is not surged. surgeBps is clamped to the rule's range.
func Compute(r Rule, distanceM, durationS int64, surgeBps int32, promo *Promo) (Price, error) {
	if distanceM < 0 || distanceM > MaxDistanceM || durationS < 0 || durationS > MaxDurationS {
		return Price{}, fmt.Errorf("%w: distance must be 0..%d m and duration 0..%d s",
			ErrInvalid, MaxDistanceM, MaxDurationS)
	}
	surgeBps = ClampSurge(surgeBps, r.MaxSurgeBps)

	var b Breakdown
	b.BaseFare = r.BaseFare
	b.DistanceFare = divRound(r.PerKm*distanceM, 1000)
	b.TimeFare = divRound(r.PerMinute*durationS, 60)
	metered := b.BaseFare + b.DistanceFare + b.TimeFare
	b.SurgeAmount = divRound(metered*int64(surgeBps), int64(OneX)) - metered
	b.BookingFee = r.BookingFee
	fare := metered + b.SurgeAmount + b.BookingFee
	if fare < r.MinimumFare {
		b.MinimumAdjust = r.MinimumFare - fare
		fare = r.MinimumFare
	}

	p := Price{Breakdown: b, SurgeBps: surgeBps, Fare: fare}
	if promo != nil {
		// percent_off < 100% (DB check), so discount < fare and total >= 1.
		p.Discount = min(fare*int64(promo.PercentOffBps)/int64(OneX), promo.MaxDiscount)
	}
	p.Total = p.Fare - p.Discount
	return p, nil
}

// Commission is the platform's share of a gross fare, rounded half up.
func Commission(fare int64, commissionBps int32) int64 {
	return divRound(fare*int64(commissionBps), int64(OneX))
}
