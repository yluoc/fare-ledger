package recon

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Job struct {
	Pool *pgxpool.Pool
	// Days an unmatched item may wait for its counterpart before it is a
	// break. Settlement is usually next-day, so 2 leaves a day of slack.
	Grace int
	// Breaks open longer than this are listed as stale in the report and
	// trigger an issue even when nothing new broke.
	StaleAfter int
	Filer      Filer // nil: don't file
	// AllowOpenDay lets tests reconcile today or later; in production a day
	// is reconciled only once it is over.
	AllowOpenDay bool
	Now          func() time.Time
}

// Run reconciles one business date: it loads that day's ledger movements and
// settlement rows, re-matches everything still unmatched, writes the report
// and files an issue if needed. Re-running a date is safe: loading is
// idempotent, matching only moves items forward, and an issue is filed at
// most once per date.
func (j *Job) Run(ctx context.Context, date time.Time, feed []FeedRow) (*Report, error) {
	date = date.UTC().Truncate(24 * time.Hour)
	now := time.Now
	if j.Now != nil {
		now = j.Now
	}
	if !j.AllowOpenDay && !date.Before(now().UTC().Truncate(24*time.Hour)) {
		return nil, fmt.Errorf("%s is not over yet", date.Format(time.DateOnly))
	}
	for _, r := range feed {
		if !r.SettlementDate.Equal(date) {
			return nil, fmt.Errorf("feed row %s settles on %s, not %s", r.TxnID,
				r.SettlementDate.Format(time.DateOnly), date.Format(time.DateOnly))
		}
	}

	// READ COMMITTED on purpose: under REPEATABLE READ the snapshot would be
	// taken by the lock statement below, before a concurrent run commits.
	tx, err := j.Pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	// One reconciliation at a time; a second one waits.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('recon'))`); err != nil {
		return nil, err
	}

	start := time.Now()
	moves, err := LedgerMovements(ctx, tx, date)
	if err != nil {
		return nil, err
	}
	loadLedgerMs := time.Since(start).Milliseconds()

	// Cutover: rows for movements before the first reconciled day (a late
	// settlement in the first file) have no ledger side loaded, and would
	// all turn into false missing_in_ledger breaks.
	var first time.Time
	if err := tx.QueryRow(ctx, `SELECT coalesce(min(business_date), $1) FROM recon_items`, date).Scan(&first); err != nil {
		return nil, err
	}
	kept := feed[:0:0]
	for _, r := range feed {
		if !r.EventDate.Before(first) {
			kept = append(kept, r)
		}
	}
	preCutover := len(feed) - len(kept)
	if err := load(ctx, tx, date, moves, kept); err != nil {
		return nil, err
	}

	items, err := unmatchedGroups(ctx, tx, date)
	if err != nil {
		return nil, err
	}
	changes := Match(items, date, j.Grace)
	if err := apply(ctx, tx, date, changes); err != nil {
		return nil, err
	}

	rep, err := buildReport(ctx, tx, date, j.StaleAfter)
	if err != nil {
		return nil, err
	}
	rep.Loaded = LoadStats{LedgerMovements: len(moves), FeedRows: len(feed), PreCutover: preCutover, LedgerQueryMs: loadLedgerMs}
	rep.Changed = len(changes)
	b, err := json.Marshal(rep)
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO recon_runs (business_date, report) VALUES ($1, $2)
		ON CONFLICT (business_date) DO UPDATE SET report = EXCLUDED.report, ran_at = now()`, date, b); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	rep.IssueRef, err = j.file(ctx, rep)
	return rep, err
}

// load inserts the day's items; items already loaded (a re-run) are left
// alone.
func load(ctx context.Context, tx pgx.Tx, date time.Time, moves []LedgerMovement, feed []FeedRow) error {
	var side, source, key, cur []string
	var amount []int64
	var bdate []time.Time
	var detail [][]byte
	for _, m := range moves {
		d, _ := json.Marshal(map[string]any{"kind": m.Kind})
		side, source, key, cur = append(side, string(Ledger)), append(source, fmt.Sprint(m.EntryID)), append(key, m.Key), append(cur, m.Currency)
		amount, bdate, detail = append(amount, m.Amount), append(bdate, date), append(detail, d)
	}
	for _, r := range feed {
		d, _ := json.Marshal(map[string]any{"type": r.Type, "ref": r.Ref, "amount": r.Amount,
			"event_date": r.EventDate.Format(time.DateOnly)})
		side, source, key, cur = append(side, string(Processor)), append(source, r.TxnID), append(key, r.MatchKey()), append(cur, r.Currency)
		amount, bdate, detail = append(amount, r.ClearingAmount()), append(bdate, date), append(detail, d)
	}
	if len(side) == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, `
		INSERT INTO recon_items (side, source_id, match_key, amount, currency, business_date, detail, opened_on)
		SELECT s, src, k, a, c, d, det, $8
		FROM unnest($1::text[], $2::text[], $3::text[], $4::bigint[], $5::text[], $6::date[], $7::jsonb[])
			AS u(s, src, k, a, c, d, det)
		ON CONFLICT (side, source_id) DO NOTHING`,
		side, source, key, amount, cur, bdate, detail, date)
	return err
}

// unmatchedGroups loads every item sharing a match key with an unmatched
// item, matched ones included (Match needs them to spot duplicates).
func unmatchedGroups(ctx context.Context, tx pgx.Tx, date time.Time) ([]Item, error) {
	rows, err := tx.Query(ctx, `
		SELECT id, side, source_id, match_key, amount, currency, business_date, status,
		       coalesce(break_type, ''), coalesce(matched_with, 0)
		FROM recon_items
		WHERE business_date <= $1 AND match_key IN (
			SELECT match_key FROM recon_items WHERE status <> 'matched' AND business_date <= $1)`, date)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Item, error) {
		var it Item
		var side, status string
		err := r.Scan(&it.ID, &side, &it.SourceID, &it.Key, &it.Amount, &it.Currency, &it.Date,
			&status, &it.BreakType, &it.MatchedWith)
		it.Side, it.Status = Side(side), Status(status)
		return it, err
	})
}

func apply(ctx context.Context, tx pgx.Tx, date time.Time, changes []Change) error {
	if len(changes) == 0 {
		return nil
	}
	var ids, with []int64
	var status, bt []string
	var newBreak, closed []bool
	for _, c := range changes {
		ids, with = append(ids, c.ID), append(with, c.MatchedWith)
		status, bt = append(status, string(c.Status)), append(bt, c.BreakType)
		newBreak, closed = append(newBreak, c.NewBreak), append(closed, c.Closed)
	}
	_, err := tx.Exec(ctx, `
		UPDATE recon_items r SET
			status       = u.status,
			break_type   = nullif(u.bt, ''),
			matched_with = nullif(u.partner, 0),
			broke_on     = CASE WHEN u.new_break THEN $7::date ELSE r.broke_on END,
			closed_on    = CASE WHEN u.closed THEN $7::date ELSE r.closed_on END
		FROM unnest($1::bigint[], $2::text[], $3::text[], $4::bigint[], $5::bool[], $6::bool[])
			AS u(id, status, bt, partner, new_break, closed)
		WHERE r.id = u.id`, ids, status, bt, with, newBreak, closed, date)
	return err
}

func (j *Job) file(ctx context.Context, rep *Report) (string, error) {
	if j.Filer == nil || !rep.NeedsAttention() {
		return "", nil
	}
	// Claim the date first, so two runs of one date can't both file.
	tag, err := j.Pool.Exec(ctx, `UPDATE recon_runs SET issue_ref = 'filing'
		WHERE business_date = $1 AND issue_ref IS NULL`, rep.Date)
	if err != nil {
		return "", err
	}
	if tag.RowsAffected() == 0 {
		var ref string
		err := j.Pool.QueryRow(ctx, `SELECT issue_ref FROM recon_runs WHERE business_date = $1`, rep.Date).Scan(&ref)
		return ref, err // filed (or being filed) by an earlier run of this date
	}
	ref, err := j.Filer.File(ctx, rep.Issue())
	if err != nil {
		// Release the claim so the next run retries.
		_, _ = j.Pool.Exec(context.Background(), `UPDATE recon_runs SET issue_ref = NULL WHERE business_date = $1`, rep.Date)
		return "", fmt.Errorf("file issue: %w", err)
	}
	_, err = j.Pool.Exec(ctx, `UPDATE recon_runs SET issue_ref = $2 WHERE business_date = $1`, rep.Date, ref)
	return ref, err
}
