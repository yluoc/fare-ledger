package recon

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"strconv"
	"time"
)

// FeedRow is one row of a processor settlement file.
type FeedRow struct {
	TxnID          string // processor's transaction ID
	Ref            string // merchant reference: the ledger idempotency key we sent
	Type           string // CHARGE (we collected), PAYOUT (we paid out), CHARGEBACK (a charge reversed)
	Amount         int64  // positive minor units
	Currency       string
	EventDate      time.Time // when it happened at the processor
	SettlementDate time.Time // the file it is in
}

// MatchKey is the value the row is matched on. A chargeback matches the
// ledger reversal that was booked for it, not the original charge.
func (r FeedRow) MatchKey() string {
	if r.Type == "CHARGEBACK" {
		return ChargebackKeyPrefix + r.TxnID
	}
	return r.Ref
}

// ClearingAmount is the row's amount as it appears on the matching ledger
// entry of the processor_clearing account. The ledger books a top-up as
// wallet +A, clearing -A, so a CHARGE of A matches -A. A payout is driver -A,
// clearing +A, so a PAYOUT matches +A. A chargeback takes a charge back, and
// its reversal (wallet -A, clearing +A) matches +A.
func (r FeedRow) ClearingAmount() int64 {
	if r.Type == "CHARGE" {
		return -r.Amount
	}
	return r.Amount
}

var feedHeader = []string{"processor_txn_id", "merchant_reference", "type", "amount", "currency", "event_date", "settlement_date"}

func WriteFeed(w io.Writer, rows []FeedRow) error {
	cw := csv.NewWriter(w)
	if err := cw.Write(feedHeader); err != nil {
		return err
	}
	for _, r := range rows {
		if err := cw.Write([]string{r.TxnID, r.Ref, r.Type, strconv.FormatInt(r.Amount, 10), r.Currency,
			r.EventDate.Format(time.DateOnly), r.SettlementDate.Format(time.DateOnly)}); err != nil {
			return err
		}
	}
	cw.Flush()
	return cw.Error()
}

// ReadFeed parses a settlement file. It rejects the whole file if any row is
// badly formed or has a different settlement date. A file that is only half
// loaded would cause many false missing_in_processor breaks two days later.
func ReadFeed(r io.Reader, settlementDate time.Time) ([]FeedRow, error) {
	cr := csv.NewReader(r)
	cr.FieldsPerRecord = len(feedHeader)
	head, err := cr.Read()
	if err != nil {
		return nil, fmt.Errorf("feed header: %w", err)
	}
	for i, h := range feedHeader {
		if head[i] != h {
			return nil, fmt.Errorf("feed header column %d is %q, want %q", i, head[i], h)
		}
	}
	var rows []FeedRow
	seen := map[string]bool{}
	for line := 2; ; line++ {
		rec, err := cr.Read()
		if errors.Is(err, io.EOF) {
			return rows, nil
		}
		if err != nil {
			return nil, fmt.Errorf("feed line %d: %w", line, err)
		}
		row, err := parseRow(rec)
		if err != nil {
			return nil, fmt.Errorf("feed line %d: %w", line, err)
		}
		if !row.SettlementDate.Equal(settlementDate) {
			return nil, fmt.Errorf("feed line %d: settlement date %s in the file for %s", line,
				row.SettlementDate.Format(time.DateOnly), settlementDate.Format(time.DateOnly))
		}
		if seen[row.TxnID] {
			return nil, fmt.Errorf("feed line %d: processor_txn_id %s repeated", line, row.TxnID)
		}
		seen[row.TxnID] = true
		rows = append(rows, row)
	}
}

func parseRow(rec []string) (FeedRow, error) {
	r := FeedRow{TxnID: rec[0], Ref: rec[1], Type: rec[2], Currency: rec[4]}
	switch {
	case r.TxnID == "" || r.Ref == "":
		return r, errors.New("empty processor_txn_id or merchant_reference")
	case r.Type != "CHARGE" && r.Type != "PAYOUT" && r.Type != "CHARGEBACK":
		return r, fmt.Errorf("unknown type %q", r.Type)
	case len(r.Currency) != 3:
		return r, fmt.Errorf("bad currency %q", r.Currency)
	}
	var err error
	if r.Amount, err = strconv.ParseInt(rec[3], 10, 64); err != nil || r.Amount <= 0 {
		return r, fmt.Errorf("bad amount %q", rec[3])
	}
	if r.EventDate, err = time.Parse(time.DateOnly, rec[5]); err != nil {
		return r, err
	}
	if r.SettlementDate, err = time.Parse(time.DateOnly, rec[6]); err != nil {
		return r, err
	}
	return r, nil
}
