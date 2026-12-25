package recon_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"fareledger/internal/db"
	"fareledger/internal/ledger"
	"fareledger/internal/recon"
	"fareledger/internal/recon/procsim"
)

// freshDB creates an empty, migrated database for one test. Reconciliation
// looks at every processor_clearing account, so it can't share a database
// with tests that post top-ups at the same time.
func freshDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		t.Skip("DATABASE_URL is required")
	}
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	name := fmt.Sprintf("recon_test_%d", rand.Uint32())
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(dsn)
	u.Path = "/" + name
	pool, err := pgxpool.New(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		pool.Close()
		_, _ = admin.Exec(context.Background(), "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
		admin.Close()
	})
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	return pool
}

type world struct {
	t        *testing.T
	l        *ledger.Ledger
	clearing string
	platform string
	n        int
}

func (w *world) post(key, kind string, legs ...ledger.Leg) {
	w.t.Helper()
	if _, err := w.l.Post(context.Background(), ledger.TransferRequest{
		IdempotencyKey: key, Kind: kind, Currency: "USD", Legs: legs}); err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) account(kind string, neg bool) string {
	w.t.Helper()
	a, err := w.l.CreateAccount(context.Background(), kind, "USD", neg)
	if err != nil {
		w.t.Fatal(err)
	}
	return a.ID
}

// activity posts top-ups (the processor collects money for us) and payouts
// (we pay out through the processor). These are the two kinds of movement
// that go through the processor.
func (w *world) activity(n int) {
	for range n {
		w.n++
		amt := int64(100 + rand.IntN(10_000))
		if w.n%4 == 0 {
			driver := w.account(ledger.KindDriverPayable, false)
			w.post(fmt.Sprintf("earn-%d", w.n), "fare",
				ledger.Leg{AccountID: driver, Amount: amt}, ledger.Leg{AccountID: w.platform, Amount: -amt})
			w.post(fmt.Sprintf("payout:p-%d", w.n), "payout",
				ledger.Leg{AccountID: driver, Amount: -amt}, ledger.Leg{AccountID: w.clearing, Amount: amt})
			continue
		}
		wallet := w.account(ledger.KindRiderWallet, false)
		w.post(fmt.Sprintf("topup-%d", w.n), "topup",
			ledger.Leg{AccountID: wallet, Amount: amt}, ledger.Leg{AccountID: w.clearing, Amount: -amt})
	}
}

func breakSet(t *testing.T, pool *pgxpool.Pool) map[string]bool {
	t.Helper()
	rows, err := pool.Query(context.Background(), `SELECT DISTINCT match_key || ' ' || break_type
		FROM recon_items WHERE status = 'break'`)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out[s] = true
	}
	return out
}

func TestJobAcrossDays(t *testing.T) {
	pool := freshDB(t)
	ctx := context.Background()
	w := &world{t: t, l: ledger.New(pool)}
	w.clearing = w.account(ledger.KindProcessorClearing, true)
	w.platform = w.account(ledger.KindPlatformRevenue, true)
	w.activity(400)

	// Everything is posted today (the ledger uses now() as the time), so
	// "today" is business day 0, and the next days have no new movements.
	// That is enough to see late settlements arrive, and unmatched items get
	// old and become breaks.
	today := time.Now().UTC().Truncate(24 * time.Hour)
	cfg := procsim.Config{Seed: 7, Missing: 0.02, Mismatch: 0.02, Duplicate: 0.02, Late: 0.1,
		Chargeback: 0.02, Extra: 0.02}
	moves, err := recon.LedgerMovements(ctx, pool, today)
	if err != nil {
		t.Fatal(err)
	}
	if len(moves) != 400 {
		t.Fatalf("%d ledger movements, want 400", len(moves))
	}

	issues := t.TempDir()
	job := &recon.Job{Pool: pool, Grace: 2, StaleAfter: 7, Filer: recon.DirFiler{Dir: issues}, AllowOpenDay: true}
	want := map[string]bool{}
	var lateKeys []string
	feeds := map[int][]recon.FeedRow{}
	var reports []*recon.Report
	for d := range 4 {
		var todayMoves, yesterday []recon.LedgerMovement
		if d == 0 {
			todayMoves = moves
		}
		if d == 1 {
			yesterday = moves
		}
		feed, truth := procsim.Generate(cfg, today.AddDate(0, 0, d), todayMoves, yesterday)
		feeds[d] = feed
		for _, a := range truth {
			if a.Late {
				lateKeys = append(lateKeys, a.Key)
			} else {
				want[a.Key+" "+a.Break] = true
			}
		}
		// Write to CSV and read it back, like production does.
		var buf bytes.Buffer
		if err := recon.WriteFeed(&buf, feed); err != nil {
			t.Fatal(err)
		}
		parsed, err := recon.ReadFeed(&buf, today.AddDate(0, 0, d))
		if err != nil {
			t.Fatal(err)
		}
		rep, err := job.Run(ctx, today.AddDate(0, 0, d), parsed)
		if err != nil {
			t.Fatal(err)
		}
		reports = append(reports, rep)
		if rep.Drift.LoadGap != 0 {
			t.Fatalf("day %d: load gap %d", d, rep.Drift.LoadGap)
		}
		if rep.Drift.Drift != rep.Drift.FromPending+rep.Drift.FromBreaks {
			t.Fatalf("day %d: drift %d != pending %d + breaks %d", d, rep.Drift.Drift, rep.Drift.FromPending, rep.Drift.FromBreaks)
		}
		for _, c := range rep.Integrity {
			if !c.OK {
				t.Fatalf("day %d: integrity %s: %s", d, c.Name, c.Detail)
			}
		}
	}
	if len(want) < 5 || len(lateKeys) == 0 {
		t.Fatalf("simulator injected too little to test: %d breaks, %d late", len(want), len(lateKeys))
	}
	got := breakSet(t, pool)
	if fmt.Sprint(keys(got)) != fmt.Sprint(keys(want)) {
		t.Fatalf("breaks\n got  %v\n want %v", keys(got), keys(want))
	}
	if reports[3].Pending.Count != 0 {
		t.Fatalf("%d items still pending after the grace period", reports[3].Pending.Count)
	}
	for _, k := range lateKeys {
		var st string
		if err := pool.QueryRow(ctx, `SELECT status FROM recon_items WHERE side = 'ledger' AND match_key = $1`, k).Scan(&st); err != nil {
			t.Fatal(err)
		}
		if st != "matched" {
			t.Fatalf("late settlement %s is %s", k, st)
		}
	}

	// Running a day again changes nothing and files no new issue.
	filed, _ := os.ReadDir(issues)
	again, err := job.Run(ctx, today.AddDate(0, 0, 3), feeds[3])
	if err != nil {
		t.Fatal(err)
	}
	if again.Changed != 0 || again.Matched != reports[3].Matched || len(again.Stale) != len(reports[3].Stale) {
		t.Fatalf("re-run changed state: %d changes", again.Changed)
	}
	if after, _ := os.ReadDir(issues); len(after) != len(filed) {
		t.Fatalf("re-run filed again: %d issues, was %d", len(after), len(filed))
	}
	// Day 0 found the breaks that need no grace period (mismatches,
	// duplicates, chargebacks), and day 3 found the ones that got too old.
	// Both days filed an issue. Days 1-2 may or may not have filed one.
	if reports[0].IssueRef == "" || reports[3].IssueRef == "" {
		t.Fatalf("issues not filed: day0 %q day3 %q", reports[0].IssueRef, reports[3].IssueRef)
	}
	body, _ := os.ReadFile(reports[0].IssueRef)
	if !strings.Contains(string(body), "amount_mismatch") {
		t.Fatalf("issue does not list the breaks:\n%s", body)
	}

	// After we book the chargeback reversal, the next run resolves its break.
	var cbKey, cbTxn string
	var cbAmt int64
	for k := range want {
		if strings.HasPrefix(k, recon.ChargebackKeyPrefix) {
			cbKey = strings.Fields(k)[0]
		}
	}
	if err := pool.QueryRow(ctx, `SELECT source_id, amount FROM recon_items WHERE match_key = $1`, cbKey).Scan(&cbTxn, &cbAmt); err != nil {
		t.Fatal(err)
	}
	wallet := w.account(ledger.KindRiderWallet, true)
	w.post(cbKey, "chargeback", ledger.Leg{AccountID: wallet, Amount: -cbAmt}, ledger.Leg{AccountID: w.clearing, Amount: cbAmt})
	fixed, err := job.Run(ctx, today, feeds[0])
	if err != nil {
		t.Fatal(err)
	}
	if fixed.ResolvedNow < 1 || breakSet(t, pool)[cbKey+" "+recon.UnbookedChargeback] {
		t.Fatalf("chargeback %s (%s) still a break after booking it", cbKey, cbTxn)
	}
}

func TestRunRefusesAnOpenDayAndForeignRows(t *testing.T) {
	job := &recon.Job{Pool: nil}
	today := time.Now().UTC().Truncate(24 * time.Hour)
	if _, err := job.Run(context.Background(), today, nil); err == nil {
		t.Fatal("reconciled a day that isn't over")
	}
	job.AllowOpenDay = true
	if _, err := job.Run(context.Background(), today, []recon.FeedRow{row("p", "a", "CHARGE", 1, today.AddDate(0, 0, -1))}); err == nil {
		t.Fatal("accepted a row settling on another date")
	}
}

func TestReadFeedRejectsBadFiles(t *testing.T) {
	d := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
	head := "processor_txn_id,merchant_reference,type,amount,currency,event_date,settlement_date\n"
	for name, body := range map[string]string{
		"bad header":     "txn,ref,type,amount,currency,event_date,settlement_date\n",
		"negative":       head + "p1,a,CHARGE,-5,USD,2026-12-15,2026-12-15\n",
		"unknown type":   head + "p1,a,REFUND,5,USD,2026-12-15,2026-12-15\n",
		"other date":     head + "p1,a,CHARGE,5,USD,2026-12-15,2026-12-16\n",
		"repeated txn":   head + "p1,a,CHARGE,5,USD,2026-12-15,2026-12-15\np1,b,CHARGE,5,USD,2026-12-15,2026-12-15\n",
		"missing column": head + "p1,a,CHARGE,5,USD,2026-12-15\n",
	} {
		if _, err := recon.ReadFeed(strings.NewReader(body), d); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	rows, err := recon.ReadFeed(strings.NewReader(head+"p1,a,CHARGE,5,USD,2026-12-14,2026-12-15\n"), d)
	if err != nil || len(rows) != 1 || rows[0].ClearingAmount() != -5 {
		t.Fatalf("good file: %v %v", rows, err)
	}
}

func TestGitHubFiler(t *testing.T) {
	var got map[string]any
	var auth, path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, auth = r.URL.Path, r.Header.Get("Authorization")
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &got)
		if r.Header.Get("X-Fail") != "" {
			http.Error(w, "nope", http.StatusForbidden)
			return
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"html_url":"https://github.example/o/r/issues/7"}`))
	}))
	defer srv.Close()
	f := recon.GitHubFiler{Repo: "o/r", Token: "tok", BaseURL: srv.URL}
	ref, err := f.File(context.Background(), recon.Issue{Title: "T", Body: "B", Labels: []string{"reconciliation"}})
	if err != nil {
		t.Fatal(err)
	}
	if ref != "https://github.example/o/r/issues/7" || path != "/repos/o/r/issues" || auth != "Bearer tok" ||
		got["title"] != "T" || got["body"] != "B" {
		t.Fatalf("ref %q path %q auth %q body %v", ref, path, auth, got)
	}

	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "bad credentials", http.StatusUnauthorized)
	}))
	defer failing.Close()
	if _, err := (recon.GitHubFiler{Repo: "o/r", Token: "x", BaseURL: failing.URL}).File(context.Background(), recon.Issue{}); err == nil {
		t.Fatal("a 401 was reported as filed")
	}
}
