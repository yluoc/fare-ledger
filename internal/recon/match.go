// Package recon does reconciliation: once per business date, it compares
// the ledger's money that goes to or from the processor with the payment
// processor's settlement files.
//
// Both sides become items (table recon_items). A ledger item is one entry on
// a processor_clearing account (the account for money in transit to or from
// the processor). A processor item is one row of a settlement file.
// Items are matched on the merchant reference (our idempotency key) and on
// amount, signed as it appears on the clearing account. An item that stays
// unmatched longer than a grace period becomes a break (a problem to fix).
// Some breaks need no grace period (a wrong amount is already wrong today).
// Breaks stay open from run to run until a later run matches them. So a
// settlement that comes a day late fixes itself, and a real difference is
// reported until someone fixes it.
package recon

import (
	"sort"
	"strings"
	"time"
)

type Side string

const (
	Ledger    Side = "ledger"
	Processor Side = "processor"
)

type Status string

const (
	Open    Status = "open"
	Matched Status = "matched"
	Break   Status = "break"
)

// Break types.
const (
	MissingInProcessor   = "missing_in_processor"   // we booked it, but the processor never settled it
	MissingInLedger      = "missing_in_ledger"      // the processor settled it, but we never booked it
	AmountMismatch       = "amount_mismatch"        // both sides have it, with different amounts
	DuplicateInProcessor = "duplicate_in_processor" // settled twice
	UnbookedChargeback   = "unbooked_chargeback"    // the processor reversed a charge, but we haven't reversed it
	DuplicateInLedger    = "duplicate_in_ledger"    // two clearing entries under one reference
)

// ChargebackKeyPrefix: a chargeback is matched with a ledger reversal that
// was posted with idempotency key "chargeback:<processor txn id>".
const ChargebackKeyPrefix = "chargeback:"

type Item struct {
	ID          int64
	Side        Side
	SourceID    string
	Key         string
	Amount      int64 // signed, as on the processor_clearing account
	Currency    string
	Date        time.Time // business date (UTC midnight)
	Status      Status
	BreakType   string
	MatchedWith int64
}

// Change is the new state of an item after a run.
type Change struct {
	ID          int64
	Status      Status
	BreakType   string // kept when a break is matched late, as history
	MatchedWith int64
	NewBreak    bool // became a break in this run
	Closed      bool // was a break, and got matched in this run
}

// Match decides the state of every given item on runDate. For each match key
// that has an unmatched item, items must hold every item with that key,
// matched or not: a new row is a duplicate only because of earlier matches.
// Unmatched items older than grace days become breaks.
func Match(items []Item, runDate time.Time, grace int) []Change {
	type group struct{ ledger, processor []*Item }
	groups := map[string]*group{}
	var keys []string
	for i := range items {
		it := &items[i]
		k := it.Key + "\x00" + it.Currency
		g := groups[k]
		if g == nil {
			g = &group{}
			groups[k] = g
			keys = append(keys, k)
		}
		if it.Side == Ledger {
			g.ledger = append(g.ledger, it)
		} else {
			g.processor = append(g.processor, it)
		}
	}
	sort.Strings(keys)

	var changes []Change
	set := func(it *Item, st Status, bt string, with int64) {
		c := Change{ID: it.ID, Status: st, BreakType: bt, MatchedWith: with}
		if st == Matched && it.Status == Break {
			c.Closed = true
			c.BreakType = it.BreakType
		}
		if st == Break && (it.Status != Break || it.BreakType != bt) {
			c.NewBreak = true
		}
		if c.Status != it.Status || c.BreakType != it.BreakType || c.MatchedWith != it.MatchedWith {
			changes = append(changes, c)
		}
	}
	aged := func(it *Item) bool { return runDate.Sub(it.Date) > time.Duration(grace)*24*time.Hour }

	for _, k := range keys {
		g := groups[k]
		byID := func(s []*Item) { sort.Slice(s, func(i, j int) bool { return s[i].ID < s[j].ID }) }
		byID(g.ledger)
		byID(g.processor)

		// Items that are already decided stay as they are: matched pairs, and
		// mismatch pairs (a wrong amount is fixed by a ledger adjustment,
		// not by pairing the items in a new way).
		paired := false
		var lu, pu []*Item
		for _, it := range g.ledger {
			if it.Status == Matched || (it.BreakType == AmountMismatch && it.MatchedWith != 0) {
				paired = true
			} else {
				lu = append(lu, it)
			}
		}
		for _, it := range g.processor {
			if it.Status == Matched || (it.BreakType == AmountMismatch && it.MatchedWith != 0) {
				paired = true
			} else {
				pu = append(pu, it)
			}
		}

		// First pair items with equal amounts. Then pair what is left one to
		// one, as mismatches.
		usedP := make([]bool, len(pu))
		var restL []*Item
		for _, l := range lu {
			found := false
			for j, p := range pu {
				if !usedP[j] && p.Amount == l.Amount {
					usedP[j], found, paired = true, true, true
					set(l, Matched, "", p.ID)
					set(p, Matched, "", l.ID)
					break
				}
			}
			if !found {
				restL = append(restL, l)
			}
		}
		var restP []*Item
		for j, p := range pu {
			if !usedP[j] {
				restP = append(restP, p)
			}
		}
		for len(restL) > 0 && len(restP) > 0 {
			l, p := restL[0], restP[0]
			restL, restP = restL[1:], restP[1:]
			paired = true
			set(l, Break, AmountMismatch, p.ID)
			set(p, Break, AmountMismatch, l.ID)
		}

		for _, p := range restP {
			switch {
			case paired:
				set(p, Break, DuplicateInProcessor, 0)
			case strings.HasPrefix(p.Key, ChargebackKeyPrefix):
				set(p, Break, UnbookedChargeback, 0)
			case aged(p):
				set(p, Break, MissingInLedger, 0)
			default:
				set(p, Open, "", 0)
			}
		}
		for _, l := range restL {
			switch {
			case paired:
				set(l, Break, DuplicateInLedger, 0)
			case aged(l):
				set(l, Break, MissingInProcessor, 0)
			default:
				set(l, Open, "", 0)
			}
		}
	}
	return changes
}
