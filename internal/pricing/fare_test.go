package pricing

import (
	"testing"

	"pgregory.net/rapid"
)

var testRule = Rule{
	Region: "nyc", Version: 1, Currency: "USD",
	BaseFare: 250, PerKm: 120, PerMinute: 30, MinimumFare: 700, BookingFee: 200,
	MaxSurgeBps: 30000, CommissionBps: 2500,
}

// The worked example from docs/design.md.
func TestComputeWorkedExample(t *testing.T) {
	promo := &Promo{PercentOffBps: 2000, MaxDiscount: 300}
	p, err := Compute(testRule, 5250, 900, 15000, promo)
	if err != nil {
		t.Fatal(err)
	}
	want := Breakdown{BaseFare: 250, DistanceFare: 630, TimeFare: 450, SurgeAmount: 665, BookingFee: 200}
	if p.Breakdown != want || p.Fare != 2195 || p.Discount != 300 || p.Total != 1895 || p.SurgeBps != 15000 {
		t.Fatalf("got %+v", p)
	}
	if c := Commission(p.Fare, testRule.CommissionBps); c != 549 { // 548.75 rounds up
		t.Fatalf("commission = %d", c)
	}
}

func TestComputeEdges(t *testing.T) {
	r := testRule
	r.PerKm = 125
	// 4 m at 125/km = 0.5 cents: rounds half up to 1. 3 m = 0.375: rounds to 0.
	for m, want := range map[int64]int64{3: 0, 4: 1} {
		p, _ := Compute(r, m, 0, OneX, nil)
		if p.Breakdown.DistanceFare != want {
			t.Errorf("%d m: distance fare %d, want %d", m, p.Breakdown.DistanceFare, want)
		}
	}

	p, _ := Compute(testRule, 100, 60, OneX, nil) // short trip hits the minimum
	if p.Fare != 700 || p.Breakdown.MinimumAdjust != 208 {
		t.Errorf("minimum fare: %+v", p)
	}

	hi, _ := Compute(testRule, 1000, 60, 50000, nil)
	lo, _ := Compute(testRule, 1000, 60, 5000, nil)
	if hi.SurgeBps != 30000 || lo.SurgeBps != OneX {
		t.Errorf("surge clamp: hi %d lo %d", hi.SurgeBps, lo.SurgeBps)
	}

	for _, bad := range [][2]int64{{-1, 0}, {0, -1}, {MaxDistanceM + 1, 0}, {0, MaxDurationS + 1}} {
		if _, err := Compute(testRule, bad[0], bad[1], OneX, nil); err == nil {
			t.Errorf("accepted distance %d duration %d", bad[0], bad[1])
		}
	}
}

func TestComputeProperties(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		r := Rule{
			BaseFare:      rapid.Int64Range(0, 1000).Draw(rt, "base"),
			PerKm:         rapid.Int64Range(0, 1000).Draw(rt, "per_km"),
			PerMinute:     rapid.Int64Range(0, 500).Draw(rt, "per_min"),
			MinimumFare:   rapid.Int64Range(1, 2000).Draw(rt, "min"),
			BookingFee:    rapid.Int64Range(0, 500).Draw(rt, "fee"),
			MaxSurgeBps:   rapid.Int32Range(OneX, 50000).Draw(rt, "max_surge"),
			CommissionBps: rapid.Int32Range(0, 10000).Draw(rt, "commission"),
		}
		d := rapid.Int64Range(0, MaxDistanceM-1).Draw(rt, "distance")
		s := rapid.Int64Range(0, MaxDurationS-1).Draw(rt, "duration")
		surge := rapid.Int32Range(0, 60000).Draw(rt, "surge")
		var promo *Promo
		if rapid.Bool().Draw(rt, "promo") {
			promo = &Promo{
				PercentOffBps: rapid.Int32Range(1, 9999).Draw(rt, "pct"),
				MaxDiscount:   rapid.Int64Range(1, 1_000_000).Draw(rt, "max_discount"),
			}
		}
		p, err := Compute(r, d, s, surge, promo)
		if err != nil {
			rt.Fatal(err)
		}
		b := p.Breakdown
		if sum := b.BaseFare + b.DistanceFare + b.TimeFare + b.SurgeAmount + b.BookingFee + b.MinimumAdjust; sum != p.Fare {
			rt.Fatalf("breakdown sums to %d, fare %d", sum, p.Fare)
		}
		if p.Fare < r.MinimumFare || b.SurgeAmount < 0 {
			rt.Fatalf("fare %d below minimum %d or negative surge %d", p.Fare, r.MinimumFare, b.SurgeAmount)
		}
		if p.Discount < 0 || p.Discount >= p.Fare || p.Total != p.Fare-p.Discount || p.Total < 1 {
			rt.Fatalf("bad discount: %+v", p)
		}
		if c := Commission(p.Fare, r.CommissionBps); c < 0 || c > p.Fare {
			rt.Fatalf("commission %d outside [0, %d]", c, p.Fare)
		}
		// More distance, more time or more surge never makes a trip cheaper.
		for _, more := range []struct {
			d, s  int64
			surge int32
		}{{d + 1, s, surge}, {d, s + 1, surge}, {d, s, surge + 1}} {
			q, _ := Compute(r, more.d, more.s, more.surge, nil)
			base, _ := Compute(r, d, s, surge, nil)
			if q.Fare < base.Fare {
				rt.Fatalf("fare decreased from %d to %d for %+v", base.Fare, q.Fare, more)
			}
		}
	})
}
