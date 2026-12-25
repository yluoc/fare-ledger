// Package procsim fakes a payment processor's daily settlement file. It adds
// errors (discrepancies) on purpose at known rates, and also returns an
// answer key: the list of errors it added. Reconciliation tests run the real
// job on these files. The job must find exactly the added errors, no more
// and no fewer.
//
// Every decision comes from a hash of (seed, merchant reference). So making
// one day's file gives the same result as making all files in order: a
// settlement that is late on day D shows up in the file of D+1, no matter
// how the files are made.
package procsim

import (
	"encoding/binary"
	"fmt"
	"hash/fnv"
	"math"
	"time"

	"fareledger/internal/recon"
)

type Config struct {
	Seed uint64
	// Fraction of ledger movements that, in this order: never settle; settle
	// with a wrong amount; settle twice; settle a day late (not a break);
	// get charged back (charges only).
	Missing, Mismatch, Duplicate, Late, Chargeback float64
	// Settlement rows that have no matching ledger movement, as a fraction of
	// the day's ledger movements.
	Extra float64
}

// Default is about one discrepancy of each kind per thousand movements.
var Default = Config{Seed: 1, Missing: 0.001, Mismatch: 0.001, Duplicate: 0.001,
	Late: 0.02, Chargeback: 0.0005, Extra: 0.001}

// Anomaly is one entry of the answer key: what the job should report.
type Anomaly struct {
	Key   string `json:"key"` // the match key the break will have
	Break string `json:"break"`
	// For a late settlement: no break, just a match one day later.
	Late bool `json:"late,omitempty"`
}

// Generate builds the settlement file for settlementDate from the ledger
// movements posted that day (today) and the day before (yesterday, for late
// settlements).
func Generate(cfg Config, settlementDate time.Time, today, yesterday []recon.LedgerMovement) ([]recon.FeedRow, []Anomaly) {
	var rows []recon.FeedRow
	var truth []Anomaly
	day := settlementDate.Format(time.DateOnly)
	emit := func(m recon.LedgerMovement, txn string, amount int64, typ string) {
		ref := m.Key
		rows = append(rows, recon.FeedRow{TxnID: txn, Ref: ref, Type: typ, Amount: amount,
			Currency: m.Currency, EventDate: m.Date, SettlementDate: settlementDate})
	}
	for _, m := range yesterday {
		if cfg.pick(m.Key) == "late" {
			emit(m, cfg.txnID(m.Key, ""), abs(m.Amount), typeOf(m))
		}
	}
	for _, m := range today {
		typ, amt, txn := typeOf(m), abs(m.Amount), cfg.txnID(m.Key, "")
		switch cfg.pick(m.Key) {
		case "missing":
			truth = append(truth, Anomaly{Key: m.Key, Break: recon.MissingInProcessor})
		case "mismatch":
			delta := int64(1 + cfg.hash(m.Key, "delta")%500)
			if amt-delta <= 0 || cfg.hash(m.Key, "sign")%2 == 0 {
				delta = -delta
			}
			emit(m, txn, amt-delta, typ)
			truth = append(truth, Anomaly{Key: m.Key, Break: recon.AmountMismatch})
		case "duplicate":
			emit(m, txn, amt, typ)
			emit(m, cfg.txnID(m.Key, "dup"), amt, typ)
			truth = append(truth, Anomaly{Key: m.Key, Break: recon.DuplicateInProcessor})
		case "late":
			truth = append(truth, Anomaly{Key: m.Key, Late: true})
		case "chargeback":
			emit(m, txn, amt, typ)
			if typ == "CHARGE" {
				cb := cfg.txnID(m.Key, "cb")
				emit(m, cb, amt, "CHARGEBACK")
				truth = append(truth, Anomaly{Key: recon.ChargebackKeyPrefix + cb, Break: recon.UnbookedChargeback})
			}
		default:
			emit(m, txn, amt, typ)
		}
	}
	extra := int(math.Round(cfg.Extra * float64(len(today))))
	for i := range extra {
		ref := fmt.Sprintf("ext-%s-%d", day, i)
		rows = append(rows, recon.FeedRow{TxnID: cfg.txnID(ref, ""), Ref: ref, Type: "CHARGE",
			Amount: int64(100 + cfg.hash(ref, "amt")%10000), Currency: "USD",
			EventDate: settlementDate, SettlementDate: settlementDate})
		truth = append(truth, Anomaly{Key: ref, Break: recon.MissingInLedger})
	}
	return rows, truth
}

// typeOf: a negative clearing amount is money the processor collected for us
// (a top-up charge). A positive one is money we sent out through it (a
// payout).
func typeOf(m recon.LedgerMovement) string {
	if m.Amount < 0 {
		return "CHARGE"
	}
	return "PAYOUT"
}

func (c Config) pick(key string) string {
	u := float64(c.hash(key, "pick")%1_000_000) / 1_000_000
	for _, p := range []struct {
		name string
		rate float64
	}{{"missing", c.Missing}, {"mismatch", c.Mismatch}, {"duplicate", c.Duplicate},
		{"late", c.Late}, {"chargeback", c.Chargeback}} {
		if u < p.rate {
			return p.name
		}
		u -= p.rate
	}
	return ""
}

func (c Config) hash(key, salt string) uint64 {
	h := fnv.New64a()
	var b [8]byte
	binary.LittleEndian.PutUint64(b[:], c.Seed)
	h.Write(b[:])
	h.Write([]byte(salt))
	h.Write([]byte{0})
	h.Write([]byte(key))
	return h.Sum64()
}

func (c Config) txnID(key, salt string) string {
	return fmt.Sprintf("pt_%016x", c.hash(key, "txn"+salt))
}

func abs(n int64) int64 {
	if n < 0 {
		return -n
	}
	return n
}
