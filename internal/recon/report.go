package recon

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

type Report struct {
	Date time.Time `json:"date"`

	Loaded  LoadStats `json:"loaded"`
	Changed int       `json:"changed"` // items whose state this run changed

	Matched     int64             `json:"matched_items"`
	Pending     Bucket            `json:"pending"` // unmatched, but still within grace: only a timing gap, not a problem yet
	Breaks      map[string]Bucket `json:"breaks"`
	NewBreaks   []BreakLine       `json:"new_breaks"`
	Stale       []BreakLine       `json:"stale_breaks"`
	ResolvedNow int64             `json:"resolved_today"` // break items matched in this run

	Drift Drift `json:"drift"`

	Integrity []IntegrityCheck `json:"integrity"`

	IssueRef string `json:"issue_ref,omitempty"`
}

type LoadStats struct {
	LedgerMovements int   `json:"ledger_movements"`
	FeedRows        int   `json:"feed_rows"`
	PreCutover      int   `json:"pre_cutover_rows"` // skipped: event is before the first reconciled day
	LedgerQueryMs   int64 `json:"ledger_query_ms"`
}

type Bucket struct {
	Count  int64 `json:"count"`
	Amount int64 `json:"amount"` // signed, ledger side minus processor side
}

type BreakLine struct {
	ID       int64     `json:"id"`
	Type     string    `json:"type"`
	Side     string    `json:"side"`
	Key      string    `json:"key"`
	Amount   int64     `json:"amount"`
	Currency string    `json:"currency"`
	Since    time.Time `json:"since"`
}

// Drift is the total on the processor_clearing account minus the total in
// the processor's files, over every reconciled day. The unmatched items
// explain all of it (matched pairs cancel out). It is split into pending
// (timing) and breaks. LoadGap compares the loaded ledger items with the
// ledger itself. If it is not zero, a day in the window was never
// reconciled, or an item failed to load.
type Drift struct {
	From           time.Time `json:"from"`
	LedgerTotal    int64     `json:"ledger_total"`
	ProcessorTotal int64     `json:"processor_total"`
	Drift          int64     `json:"drift"`
	FromPending    int64     `json:"from_pending"`
	FromBreaks     int64     `json:"from_breaks"`
	LoadGap        int64     `json:"load_gap"`
}

type IntegrityCheck struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
	Ms     int64  `json:"ms"`
}

// NeedsAttention: true when there is something a person must look at today.
func (r *Report) NeedsAttention() bool {
	if len(r.NewBreaks) > 0 || len(r.Stale) > 0 || r.Drift.LoadGap != 0 {
		return true
	}
	for _, c := range r.Integrity {
		if !c.OK {
			return true
		}
	}
	return false
}

func buildReport(ctx context.Context, tx pgx.Tx, date time.Time, staleAfter int) (*Report, error) {
	r := &Report{Date: date, Breaks: map[string]Bucket{}}
	signed := `CASE WHEN side = 'ledger' THEN amount ELSE -amount END`

	rows, err := tx.Query(ctx, `SELECT status, coalesce(break_type, ''), count(*), coalesce(sum(`+signed+`), 0)::bigint
		FROM recon_items WHERE business_date <= $1 GROUP BY 1, 2`, date)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var st, bt string
		var b Bucket
		if err := rows.Scan(&st, &bt, &b.Count, &b.Amount); err != nil {
			return nil, err
		}
		switch Status(st) {
		case Matched:
			r.Matched += b.Count
		case Open:
			r.Pending.Count += b.Count
			r.Pending.Amount += b.Amount
		case Break:
			r.Breaks[bt] = b
			r.Drift.FromBreaks += b.Amount
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	r.Drift.FromPending = r.Pending.Amount

	lines := func(where string, args ...any) ([]BreakLine, error) {
		rows, err := tx.Query(ctx, `SELECT id, break_type, side, match_key, amount, currency, broke_on
			FROM recon_items WHERE status = 'break' AND `+where+` ORDER BY broke_on, id LIMIT 200`, args...)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, func(row pgx.CollectableRow) (BreakLine, error) {
			var l BreakLine
			return l, row.Scan(&l.ID, &l.Type, &l.Side, &l.Key, &l.Amount, &l.Currency, &l.Since)
		})
	}
	if r.NewBreaks, err = lines(`broke_on = $1`, date); err != nil {
		return nil, err
	}
	if r.Stale, err = lines(`broke_on <= $1::date - $2::int`, date, staleAfter); err != nil {
		return nil, err
	}
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM recon_items WHERE closed_on = $1`,
		date).Scan(&r.ResolvedNow); err != nil {
		return nil, err
	}

	d := &r.Drift
	if err := tx.QueryRow(ctx, `SELECT coalesce(min(business_date), $1),
			coalesce(sum(amount) FILTER (WHERE side = 'ledger'), 0)::bigint,
			coalesce(sum(amount) FILTER (WHERE side = 'processor'), 0)::bigint
		FROM recon_items WHERE business_date <= $1`, date).Scan(&d.From, &d.LedgerTotal, &d.ProcessorTotal); err != nil {
		return nil, err
	}
	d.Drift = d.LedgerTotal - d.ProcessorTotal
	raw, err := clearingTotal(ctx, tx, d.From, date)
	if err != nil {
		return nil, err
	}
	d.LoadGap = raw - d.LedgerTotal

	r.Integrity, err = integrity(ctx, tx, date)
	return r, err
}

// integrity checks the ledger's own invariants for the day again. It does
// not depend on the triggers that enforce them at write time.
func integrity(ctx context.Context, tx pgx.Tx, date time.Time) ([]IntegrityCheck, error) {
	var out []IntegrityCheck
	run := func(name, sql string, ok func(int64) bool, detail string, args ...any) error {
		start := time.Now()
		var n int64
		if err := tx.QueryRow(ctx, sql, args...).Scan(&n); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		out = append(out, IntegrityCheck{Name: name, OK: ok(n), Detail: fmt.Sprintf(detail, n),
			Ms: time.Since(start).Milliseconds()})
		return nil
	}
	zero := func(n int64) bool { return n == 0 }
	if err := run("day_transactions_balanced", `SELECT count(*) FROM (
			SELECT transaction_id FROM entries
			WHERE created_at >= $1::date AND created_at < $1::date + 1
			GROUP BY transaction_id, currency HAVING sum(amount) <> 0) x`,
		zero, "%d unbalanced transactions posted that day", date); err != nil {
		return nil, err
	}
	if err := run("books_sum_to_zero", `SELECT coalesce(sum(amount), 0)::bigint FROM entries`,
		zero, "all entries sum to %d", nil...); err != nil {
		return nil, err
	}
	// A wrong checkpoint would make every balance read of that account wrong,
	// even though the entries themselves are fine. So pick some at random and
	// add up their entries again.
	if err := run("checkpoints_match_entries", `SELECT count(*) FROM (SELECT * FROM balance_checkpoints ORDER BY random() LIMIT 20) cp
			WHERE cp.balance <> (SELECT coalesce(sum(e.amount), 0) FROM entries e
				WHERE e.account_id = cp.account_id AND e.id <= cp.last_entry_id)`,
		zero, "%d of 20 sampled checkpoints disagree with their entries", nil...); err != nil {
		return nil, err
	}
	return out, nil
}

// Issue turns the report into an issue for the person who is on call.
func (r *Report) Issue() Issue {
	day := r.Date.Format(time.DateOnly)
	var parts []string
	if n := len(r.NewBreaks); n > 0 {
		parts = append(parts, fmt.Sprintf("%d new breaks", n))
	}
	if n := len(r.Stale); n > 0 {
		parts = append(parts, fmt.Sprintf("%d stale", n))
	}
	if r.Drift.LoadGap != 0 {
		parts = append(parts, "ledger not fully loaded")
	}
	for _, c := range r.Integrity {
		if !c.OK {
			parts = append(parts, c.Name+" failed")
		}
	}
	return Issue{
		Title:  fmt.Sprintf("Reconciliation %s: %s", day, strings.Join(parts, ", ")),
		Body:   r.Markdown(),
		Labels: []string{"reconciliation"},
	}
}

func money(cents int64) string {
	sign := ""
	if cents < 0 {
		sign, cents = "-", -cents
	}
	return fmt.Sprintf("%s%d.%02d", sign, cents/100, cents%100)
}

// Markdown returns the drift report as Markdown.
func (r *Report) Markdown() string {
	var b strings.Builder
	p := func(format string, a ...any) { fmt.Fprintf(&b, format+"\n", a...) }
	p("# Reconciliation report, %s", r.Date.Format(time.DateOnly))
	p("")
	p("Loaded %d ledger movements and %d settlement rows (%d skipped as before the first reconciled day); %d items changed state.",
		r.Loaded.LedgerMovements, r.Loaded.FeedRows, r.Loaded.PreCutover, r.Changed)
	p("")
	p("| | Items | Net amount |")
	p("|---|---:|---:|")
	p("| matched | %d | 0.00 |", r.Matched)
	p("| pending (within grace) | %d | %s |", r.Pending.Count, money(r.Pending.Amount))
	for _, t := range []string{MissingInProcessor, MissingInLedger, AmountMismatch, DuplicateInProcessor, UnbookedChargeback, DuplicateInLedger} {
		if bk, ok := r.Breaks[t]; ok {
			p("| break: %s | %d | %s |", t, bk.Count, money(bk.Amount))
		}
	}
	p("")
	d := r.Drift
	p("**Drift since %s:** ledger %s, processor %s, drift %s = %s pending + %s in breaks. Load gap: %s.",
		d.From.Format(time.DateOnly), money(d.LedgerTotal), money(d.ProcessorTotal), money(d.Drift),
		money(d.FromPending), money(d.FromBreaks), money(d.LoadGap))
	p("")
	p("Resolved today: %d. New breaks: %d. Stale breaks: %d.", r.ResolvedNow, len(r.NewBreaks), len(r.Stale))
	list := func(title string, ls []BreakLine) {
		if len(ls) == 0 {
			return
		}
		p("")
		p("## %s", title)
		p("")
		p("| id | type | side | reference | amount | since |")
		p("|---:|---|---|---|---:|---|")
		for _, l := range ls {
			p("| %d | %s | %s | `%s` | %s %s | %s |", l.ID, l.Type, l.Side, l.Key, money(l.Amount), l.Currency,
				l.Since.Format(time.DateOnly))
		}
	}
	list("New breaks", r.NewBreaks)
	list("Stale breaks", r.Stale)
	p("")
	p("## Ledger integrity")
	p("")
	for _, c := range r.Integrity {
		mark := "ok"
		if !c.OK {
			mark = "**FAILED**"
		}
		p("- %s %s: %s (%d ms)", mark, c.Name, c.Detail, c.Ms)
	}
	return b.String()
}
