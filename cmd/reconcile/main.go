// Command reconcile runs the nightly reconciliation (checking our ledger
// against the processor's settlement file) for one business date (default:
// yesterday, UTC).
//
//	reconcile -date 2026-12-15 -feeds out/recon/feeds -reports out/recon/reports
//
// It reads <feeds>/settlement-<date>.csv, compares it with the ledger, writes
// <reports>/recon-<date>.{md,json}, and opens an issue when a person needs to
// look. With GITHUB_REPO and GITHUB_TOKEN set, the issue goes to GitHub;
// otherwise it is a Markdown file in ISSUE_DIR (default <reports>/issues).
// Exit status 0 means nothing needs attention; 3 means an issue was opened.
// Run it from cron or a Kubernetes CronJob after the processor's file
// arrives (docs/reconciliation.md).
//
// Env: DATABASE_URL.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"fareledger/internal/db"
	"fareledger/internal/recon"
)

func main() {
	code, err := run()
	if err != nil {
		fmt.Fprintln(os.Stderr, "reconcile:", err)
		os.Exit(1)
	}
	os.Exit(code)
}

func run() (int, error) {
	dateS := flag.String("date", time.Now().UTC().AddDate(0, 0, -1).Format(time.DateOnly), "business date")
	feeds := flag.String("feeds", "out/recon/feeds", "directory with settlement-<date>.csv")
	reports := flag.String("reports", "out/recon/reports", "where to write the report")
	grace := flag.Int("grace", 2, "days an item may wait for its counterpart")
	stale := flag.Int("stale-after", 7, "days after which an open break is stale")
	allowOpen := flag.Bool("allow-open-day", false, "reconcile a day that isn't over (demos only)")
	flag.Parse()
	date, err := time.Parse(time.DateOnly, *dateS)
	if err != nil {
		return 0, err
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		return 0, err
	}
	defer pool.Close()
	if err := db.Migrate(ctx, pool); err != nil {
		return 0, err
	}

	// A missing file is an error, not an empty day. If we compared against
	// nothing, every money movement would become a break (a mismatch) two
	// days later.
	f, err := os.Open(filepath.Join(*feeds, "settlement-"+*dateS+".csv"))
	if err != nil {
		return 0, err
	}
	feed, err := recon.ReadFeed(f, date)
	f.Close()
	if err != nil {
		return 0, err
	}

	var filer recon.Filer = recon.DirFiler{Dir: env("ISSUE_DIR", filepath.Join(*reports, "issues"))}
	if repo, tok := os.Getenv("GITHUB_REPO"), os.Getenv("GITHUB_TOKEN"); repo != "" && tok != "" {
		filer = recon.GitHubFiler{Repo: repo, Token: tok}
	}
	job := &recon.Job{Pool: pool, Grace: *grace, StaleAfter: *stale, Filer: filer, AllowOpenDay: *allowOpen}
	rep, err := job.Run(ctx, date, feed)
	if err != nil {
		return 0, err
	}

	if err := os.MkdirAll(*reports, 0o755); err != nil {
		return 0, err
	}
	base := filepath.Join(*reports, "recon-"+*dateS)
	if err := os.WriteFile(base+".md", []byte(rep.Markdown()), 0o644); err != nil {
		return 0, err
	}
	b, _ := json.MarshalIndent(rep, "", "  ")
	if err := os.WriteFile(base+".json", b, 0o644); err != nil {
		return 0, err
	}
	fmt.Printf("%s: %d matched, %d pending, %d new breaks, %d stale, drift %d (load gap %d)",
		*dateS, rep.Matched, rep.Pending.Count, len(rep.NewBreaks), len(rep.Stale), rep.Drift.Drift, rep.Drift.LoadGap)
	if rep.IssueRef != "" {
		fmt.Printf("; issue: %s\n", rep.IssueRef)
		return 3, nil
	}
	fmt.Println()
	return 0, nil
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}
