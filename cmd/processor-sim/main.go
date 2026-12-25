// Command processor-sim writes the settlement file of a fake (simulated)
// payment processor for one date. It builds it from the ledger's money
// movements to and from the processor, and adds some mismatches on purpose
// (see internal/recon/procsim).
//
//	processor-sim -date 2026-12-15 -dir out/recon/feeds
//
// writes out/recon/feeds/settlement-2026-12-15.csv and the answer key (the
// list of mismatches it added) out/recon/feeds/settlement-2026-12-15.truth.json.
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

	"fareledger/internal/recon"
	"fareledger/internal/recon/procsim"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "processor-sim:", err)
		os.Exit(1)
	}
}

func run() error {
	cfg := procsim.Default
	dateS := flag.String("date", time.Now().UTC().AddDate(0, 0, -1).Format(time.DateOnly), "settlement date")
	dir := flag.String("dir", "out/recon/feeds", "output directory")
	flag.Uint64Var(&cfg.Seed, "seed", cfg.Seed, "injection seed")
	flag.Float64Var(&cfg.Missing, "missing", cfg.Missing, "rate: never settled")
	flag.Float64Var(&cfg.Mismatch, "mismatch", cfg.Mismatch, "rate: wrong amount")
	flag.Float64Var(&cfg.Duplicate, "duplicate", cfg.Duplicate, "rate: settled twice")
	flag.Float64Var(&cfg.Late, "late", cfg.Late, "rate: settled a day late")
	flag.Float64Var(&cfg.Chargeback, "chargeback", cfg.Chargeback, "rate: charged back")
	flag.Float64Var(&cfg.Extra, "extra", cfg.Extra, "rate: rows with no ledger counterpart")
	flag.Parse()
	date, err := time.Parse(time.DateOnly, *dateS)
	if err != nil {
		return err
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		return err
	}
	defer pool.Close()
	today, err := recon.LedgerMovements(ctx, pool, date)
	if err != nil {
		return err
	}
	yesterday, err := recon.LedgerMovements(ctx, pool, date.AddDate(0, 0, -1))
	if err != nil {
		return err
	}
	rows, truth := procsim.Generate(cfg, date, today, yesterday)

	if err := os.MkdirAll(*dir, 0o755); err != nil {
		return err
	}
	base := filepath.Join(*dir, "settlement-"+date.Format(time.DateOnly))
	f, err := os.Create(base + ".csv")
	if err != nil {
		return err
	}
	if err := recon.WriteFeed(f, rows); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(truth, "", "  ")
	if err := os.WriteFile(base+".truth.json", b, 0o644); err != nil {
		return err
	}
	fmt.Printf("%s: %d rows from %d ledger movements, %d injected discrepancies\n",
		base+".csv", len(rows), len(today), len(truth))
	return nil
}
