package recon_test

import (
	"fmt"
	"sort"
	"testing"
	"time"

	"pgregory.net/rapid"

	"fareledger/internal/recon"
	"fareledger/internal/recon/procsim"
)

var day0 = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

func day(n int) time.Time { return day0.AddDate(0, 0, n) }

// mem is an in-memory replacement for recon_items. It runs the job's steps
// (load, match the groups with unmatched items, apply) without a database.
type mem struct {
	items  []recon.Item
	seen   map[string]bool
	nextID int64
}

func newMem() *mem { return &mem{seen: map[string]bool{}} }

func (m *mem) add(side recon.Side, src, key string, amount int64, d time.Time) {
	if m.seen[string(side)+src] {
		return
	}
	m.seen[string(side)+src] = true
	m.nextID++
	m.items = append(m.items, recon.Item{ID: m.nextID, Side: side, SourceID: src, Key: key,
		Amount: amount, Currency: "USD", Date: d, Status: recon.Open})
}

func (m *mem) run(date time.Time, moves []recon.LedgerMovement, feed []recon.FeedRow, grace int) []recon.Change {
	for _, mv := range moves {
		m.add(recon.Ledger, fmt.Sprint(mv.EntryID), mv.Key, mv.Amount, date)
	}
	for _, r := range feed {
		m.add(recon.Processor, r.TxnID, r.MatchKey(), r.ClearingAmount(), date)
	}
	open := map[string]bool{}
	for _, it := range m.items {
		if it.Status != recon.Matched && !it.Date.After(date) {
			open[it.Key] = true
		}
	}
	var group []recon.Item
	idx := map[int64]int{}
	for i, it := range m.items {
		idx[it.ID] = i
		if open[it.Key] && !it.Date.After(date) {
			group = append(group, it)
		}
	}
	changes := recon.Match(group, date, grace)
	for _, c := range changes {
		it := &m.items[idx[c.ID]]
		it.Status, it.BreakType, it.MatchedWith = c.Status, c.BreakType, c.MatchedWith
	}
	return changes
}

func (m *mem) breaks() map[string]bool {
	out := map[string]bool{}
	for _, it := range m.items {
		if it.Status == recon.Break {
			out[it.Key+" "+it.BreakType] = true
		}
	}
	return out
}

func mv(id int64, key string, amount int64, d time.Time) recon.LedgerMovement {
	return recon.LedgerMovement{EntryID: id, Key: key, Amount: amount, Currency: "USD", Date: d}
}

func row(txn, ref, typ string, amount int64, d time.Time) recon.FeedRow {
	return recon.FeedRow{TxnID: txn, Ref: ref, Type: typ, Amount: amount, Currency: "USD",
		EventDate: d, SettlementDate: d}
}

func TestMatchCases(t *testing.T) {
	const grace = 2
	cases := []struct {
		name  string
		moves []recon.LedgerMovement // all on day 0
		feeds map[int][]recon.FeedRow
		runTo int
		want  []string // "key break_type"
	}{
		{"same day", []recon.LedgerMovement{mv(1, "a", -500, day(0))},
			map[int][]recon.FeedRow{0: {row("p1", "a", "CHARGE", 500, day(0))}}, 5, nil},
		{"payout sign", []recon.LedgerMovement{mv(1, "a", 700, day(0))},
			map[int][]recon.FeedRow{0: {row("p1", "a", "PAYOUT", 700, day(0))}}, 5, nil},
		{"wrong direction is a mismatch", []recon.LedgerMovement{mv(1, "a", 700, day(0))},
			map[int][]recon.FeedRow{0: {row("p1", "a", "CHARGE", 700, day(0))}}, 0, []string{"a amount_mismatch"}},
		{"late within grace", []recon.LedgerMovement{mv(1, "a", -500, day(0))},
			map[int][]recon.FeedRow{2: {row("p1", "a", "CHARGE", 500, day(2))}}, 5, nil},
		{"never settled", []recon.LedgerMovement{mv(1, "a", -500, day(0))}, nil, 3,
			[]string{"a missing_in_processor"}},
		{"not yet a break at grace", []recon.LedgerMovement{mv(1, "a", -500, day(0))}, nil, 2, nil},
		{"settled after it broke: closed", []recon.LedgerMovement{mv(1, "a", -500, day(0))},
			map[int][]recon.FeedRow{4: {row("p1", "a", "CHARGE", 500, day(4))}}, 5, nil},
		{"unknown to the ledger", nil,
			map[int][]recon.FeedRow{0: {row("p1", "x", "CHARGE", 500, day(0))}}, 3, []string{"x missing_in_ledger"}},
		{"duplicate on a later day", []recon.LedgerMovement{mv(1, "a", -500, day(0))},
			map[int][]recon.FeedRow{0: {row("p1", "a", "CHARGE", 500, day(0))}, 1: {row("p2", "a", "CHARGE", 500, day(1))}},
			1, []string{"a duplicate_in_processor"}},
		{"chargeback unbooked", []recon.LedgerMovement{mv(1, "a", -500, day(0))},
			map[int][]recon.FeedRow{0: {row("p1", "a", "CHARGE", 500, day(0)), row("cb1", "a", "CHARGEBACK", 500, day(0))}},
			0, []string{"chargeback:cb1 unbooked_chargeback"}},
		{"chargeback booked", []recon.LedgerMovement{mv(1, "a", -500, day(0)), mv(2, "chargeback:cb1", 500, day(0))},
			map[int][]recon.FeedRow{0: {row("p1", "a", "CHARGE", 500, day(0)), row("cb1", "a", "CHARGEBACK", 500, day(0))}},
			0, nil},
		{"mismatch then exact copy: still one mismatch, then a duplicate",
			[]recon.LedgerMovement{mv(1, "a", -500, day(0))},
			map[int][]recon.FeedRow{0: {row("p1", "a", "CHARGE", 499, day(0))}, 1: {row("p2", "a", "CHARGE", 500, day(1))}},
			1, []string{"a amount_mismatch", "a duplicate_in_processor"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := newMem()
			for d := 0; d <= c.runTo; d++ {
				var moves []recon.LedgerMovement
				if d == 0 {
					moves = c.moves
				}
				m.run(day(d), moves, c.feeds[d], grace)
			}
			got := m.breaks()
			if len(got) != len(c.want) {
				t.Fatalf("breaks %v, want %v", keys(got), c.want)
			}
			for _, w := range c.want {
				if !got[w] {
					t.Fatalf("breaks %v, want %v", keys(got), c.want)
				}
			}
		})
	}
}

// TestMatchFindsExactlyWhatWasInjected: we make random ledger days, and
// settlement files from the simulator with random discrepancy rates. We run
// the job's steps day by day, then a few empty days so every item gets past
// its grace period. The breaks must be exactly the simulator's answer key,
// and no late settlement may be a break.
func TestMatchFindsExactlyWhatWasInjected(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		cfg := procsim.Config{
			Seed:       rapid.Uint64().Draw(t, "seed"),
			Missing:    rapid.Float64Range(0, 0.1).Draw(t, "missing"),
			Mismatch:   rapid.Float64Range(0, 0.1).Draw(t, "mismatch"),
			Duplicate:  rapid.Float64Range(0, 0.1).Draw(t, "dup"),
			Late:       rapid.Float64Range(0, 0.3).Draw(t, "late"),
			Chargeback: rapid.Float64Range(0, 0.1).Draw(t, "cb"),
			Extra:      rapid.Float64Range(0, 0.1).Draw(t, "extra"),
		}
		grace := rapid.IntRange(1, 3).Draw(t, "grace")
		days := rapid.IntRange(1, 5).Draw(t, "days")
		var id int64
		ledger := map[int][]recon.LedgerMovement{}
		for d := range days {
			n := rapid.IntRange(0, 60).Draw(t, fmt.Sprintf("moves%d", d))
			for i := range n {
				id++
				amt := rapid.Int64Range(1, 100_000).Draw(t, "amt")
				if rapid.Bool().Draw(t, "charge") {
					amt = -amt
				}
				ledger[d] = append(ledger[d], mv(id, fmt.Sprintf("k-%d-%d", d, i), amt, day(d)))
			}
		}
		m := newMem()
		want := map[string]bool{}
		late := map[string]bool{}
		for d := range days + grace + 2 {
			feed, truth := procsim.Generate(cfg, day(d), ledger[d], ledger[d-1])
			for _, a := range truth {
				if a.Late {
					late[a.Key] = true
				} else {
					want[a.Key+" "+a.Break] = true
				}
			}
			m.run(day(d), ledger[d], feed, grace)
		}
		got := m.breaks()
		for k := range want {
			if !got[k] {
				t.Fatalf("injected %q not found; found %v", k, keys(got))
			}
		}
		for k := range got {
			if !want[k] {
				t.Fatalf("break %q was not injected; injected %v", k, keys(want))
			}
		}
		for _, it := range m.items {
			if late[it.Key] && it.Status != recon.Matched {
				t.Fatalf("late settlement %s ended %s/%s", it.Key, it.Status, it.BreakType)
			}
		}
	})
}

func keys(m map[string]bool) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
