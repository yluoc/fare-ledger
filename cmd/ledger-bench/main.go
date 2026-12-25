// Command ledger-bench fills a benchmark database with tens of millions of
// ledger entries and measures the most-used (hot) queries with EXPLAIN
// ANALYZE.
//
//	ledger-bench seed      -entries 50000000   # schema up to 0003, bulk load
//	ledger-bench explain   -label baseline     # measure
//	ledger-bench migrate                       # apply the rest (0004 tuning)
//	ledger-bench checkpoints                   # build balance checkpoints
//	ledger-bench explain   -label tuned
//	ledger-bench partition                     # copy into monthly partitions
//	ledger-bench explain   -label partitioned -table entries_by_month
//
// Point BENCH_DATABASE_URL at a separate database used only for this: seeding
// drops indexes and loads data with triggers turned off.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"fareledger/internal/db"
	"fareledger/internal/ledger"
)

const (
	riders  = 1_000_000
	drivers = 100_000
	// Average entries per event: 70% trips (3 legs), 25% top-ups (2),
	// 5% payouts (2).
	entriesPerEvent = 0.7*3 + 0.25*2 + 0.05*2
)

func main() {
	if len(os.Args) < 2 {
		log.Fatal("usage: ledger-bench seed|migrate|checkpoints|explain|partition [flags]")
	}
	dsn := os.Getenv("BENCH_DATABASE_URL")
	if dsn == "" {
		log.Fatal("BENCH_DATABASE_URL is required")
	}
	ctx := context.Background()
	cmd, args := os.Args[1], os.Args[2:]
	var err error
	switch cmd {
	case "seed":
		err = seed(ctx, dsn, args)
	case "migrate":
		err = withPool(ctx, dsn, func(p *pgxpool.Pool) error { return db.Migrate(ctx, p) })
	case "checkpoints":
		err = checkpoints(ctx, dsn)
	case "explain":
		err = explain(ctx, dsn, args)
	case "partition":
		err = partition(ctx, dsn)
	default:
		err = fmt.Errorf("unknown command %q", cmd)
	}
	if err != nil {
		log.Fatal(err)
	}
}

func withPool(ctx context.Context, dsn string, fn func(*pgxpool.Pool) error) error {
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return err
	}
	defer pool.Close()
	return fn(pool)
}

func exec(ctx context.Context, p *pgxpool.Pool, what, sql string, args ...any) error {
	start := time.Now()
	if _, err := p.Exec(ctx, sql, args...); err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	log.Printf("%-40s %8.1fs", what, time.Since(start).Seconds())
	return nil
}

// ---------------------------------------------------------------- seed

func seed(ctx context.Context, dsn string, args []string) error {
	fs := flag.NewFlagSet("seed", flag.ExitOnError)
	target := fs.Int64("entries", 50_000_000, "approximate number of entries")
	days := fs.Int("days", 365, "history length, ending today")
	_ = fs.Parse(args)

	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return err
	}
	// Bulk load: skip triggers (balance check, append-only) and FK checks.
	// The generator only makes balanced transactions; this is checked at the end.
	cfg.ConnConfig.RuntimeParams["session_replication_role"] = "replica"
	cfg.ConnConfig.RuntimeParams["synchronous_commit"] = "off"
	cfg.MaxConns = 2
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return err
	}
	defer pool.Close()

	if err := db.MigrateTo(ctx, pool, "0003"); err != nil {
		return err
	}
	var existing int64
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM (SELECT 1 FROM entries LIMIT 1) x`).Scan(&existing); err != nil {
		return err
	}
	if existing > 0 {
		return errors.New("entries is not empty: seed a fresh database")
	}

	// Account IDs are built from a name (md5 of the name), so the generator can
	// use them without looking them up: rider n = md5('r' || n), driver n =
	// md5('d' || n).
	if err := exec(ctx, pool, "accounts", fmt.Sprintf(`
		INSERT INTO accounts (id, kind, currency, allow_negative)
		SELECT md5('r' || n)::uuid, 'rider_wallet', 'USD', false FROM generate_series(0, %d) n
		UNION ALL SELECT md5('d' || n)::uuid, 'driver_payable', 'USD', false FROM generate_series(0, %d) n
		UNION ALL SELECT md5('platform_revenue')::uuid, 'platform_revenue', 'USD', true
		UNION ALL SELECT md5('processor_clearing')::uuid, 'processor_clearing', 'USD', true`,
		riders-1, drivers-1)); err != nil {
		return err
	}

	// Load without secondary indexes, then build them once at the end. This is
	// much faster than updating btrees with random keys row by row.
	for _, idx := range []string{"entries_account_id_idx", "entries_transaction_id_idx"} {
		if err := exec(ctx, pool, "drop "+idx, "DROP INDEX IF EXISTS "+idx); err != nil {
			return err
		}
	}

	events := int64(float64(*target) / entriesPerEvent)
	perDay := events / int64(*days)
	first := time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, -*days)
	log.Printf("seeding %d events (~%d entries) over %d days from %s", events, *target, *days, first.Format("2006-01-02"))

	// Riders and drivers are picked unevenly (random()^k): a few busy accounts
	// have thousands of entries, and many accounts have only a few.
	// IDs are added in time order, as in production.
	const daySQL = `
		WITH ev AS MATERIALIZED (
			SELECT g,
			       $1::timestamptz + ((g - $2) * $3::float8) * interval '1 second' AS ts,
			       CASE WHEN g % 20 = 0 THEN 'payout'
			            WHEN g % 20 <= 5 THEN 'topup'
			            ELSE 'charge_capture' END AS kind,
			       md5('r' || floor($5 * random() ^ 2)::bigint)::uuid   AS rider,
			       md5('d' || floor($6 * random() ^ 1.5)::bigint)::uuid AS driver,
			       (700 + floor(random() * 4000))::bigint AS fare
			FROM generate_series($2::bigint, $4::bigint) g
		), tx AS (
			INSERT INTO transactions (id, idempotency_key, request_hash, kind, currency, created_at)
			SELECT md5('t' || g)::uuid, 'seed:' || g, '\x00'::bytea, kind, 'USD', ts FROM ev
		)
		INSERT INTO entries (transaction_id, account_id, amount, currency, created_at)
		SELECT md5('t' || ev.g)::uuid, l.account_id, l.amount, 'USD', ev.ts
		FROM ev CROSS JOIN LATERAL (
			          SELECT ev.rider, -ev.fare                  WHERE ev.kind = 'charge_capture'
			UNION ALL SELECT ev.driver, ev.fare - ev.fare / 4    WHERE ev.kind = 'charge_capture'
			UNION ALL SELECT md5('platform_revenue')::uuid, ev.fare / 4 WHERE ev.kind = 'charge_capture'
			UNION ALL SELECT ev.rider, ev.fare * 4               WHERE ev.kind = 'topup'
			UNION ALL SELECT md5('processor_clearing')::uuid, -ev.fare * 4 WHERE ev.kind = 'topup'
			UNION ALL SELECT ev.driver, -ev.fare * 5             WHERE ev.kind = 'payout'
			UNION ALL SELECT md5('processor_clearing')::uuid, ev.fare * 5 WHERE ev.kind = 'payout'
		) AS l(account_id, amount)
		ORDER BY ev.g`

	start := time.Now()
	step := 86400.0 / float64(perDay)
	for d := range *days {
		lo := int64(d) * perDay
		hi := lo + perDay - 1
		if _, err := pool.Exec(ctx, daySQL, first.AddDate(0, 0, d), lo, step, hi, riders, drivers); err != nil {
			return fmt.Errorf("day %d: %w", d, err)
		}
		if (d+1)%30 == 0 || d == *days-1 {
			el := time.Since(start)
			log.Printf("day %d/%d  %.0fs elapsed, ~%.0fs left", d+1, *days, el.Seconds(),
				el.Seconds()/float64(d+1)*float64(*days-d-1))
		}
	}

	// Same definitions as migration 0001.
	if err := exec(ctx, pool, "index entries(account_id)", `CREATE INDEX entries_account_id_idx ON entries (account_id)`); err != nil {
		return err
	}
	if err := exec(ctx, pool, "index entries(transaction_id)", `CREATE INDEX entries_transaction_id_idx ON entries (transaction_id)`); err != nil {
		return err
	}
	if err := exec(ctx, pool, "vacuum analyze", `VACUUM (ANALYZE) entries, transactions, accounts`); err != nil {
		return err
	}

	var n, sum int64
	if err := pool.QueryRow(ctx, `SELECT count(*), coalesce(sum(amount), 0)::bigint FROM entries`).Scan(&n, &sum); err != nil {
		return err
	}
	if sum != 0 {
		return fmt.Errorf("seeded entries sum to %d, not 0", sum)
	}
	log.Printf("seeded %d entries, global sum 0, in %s", n, time.Since(start).Round(time.Second))
	return reportSizes(ctx, pool)
}

func reportSizes(ctx context.Context, pool *pgxpool.Pool) error {
	rows, err := pool.Query(ctx, `
		SELECT c.relname, pg_size_pretty(pg_relation_size(c.oid))
		FROM pg_class c JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = 'public' AND c.relkind IN ('r', 'i', 'p', 'I')
		  AND pg_relation_size(c.oid) > 10 * 1024 * 1024
		ORDER BY pg_relation_size(c.oid) DESC`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var name, size string
		if err := rows.Scan(&name, &size); err != nil {
			return err
		}
		log.Printf("  %-40s %s", name, size)
	}
	return rows.Err()
}

// ---------------------------------------------------------------- checkpoints

func checkpoints(ctx context.Context, dsn string) error {
	return withPool(ctx, dsn, func(p *pgxpool.Pool) error {
		start := time.Now()
		// One pass for the first build. After that, cmd/ledger-maint keeps busy
		// accounts up to date, a little at a time.
		n, err := ledger.New(p).RefreshHotCheckpoints(ctx, 1000)
		if err != nil {
			return err
		}
		log.Printf("checkpointed %d accounts (>= 1000 entries) in %s", n, time.Since(start).Round(time.Millisecond))
		return exec(ctx, p, "analyze balance_checkpoints", `ANALYZE balance_checkpoints`)
	})
}

// ---------------------------------------------------------------- partition

func partition(ctx context.Context, dsn string) error {
	return withPool(ctx, dsn, func(p *pgxpool.Pool) error {
		var lo, hi time.Time
		if err := p.QueryRow(ctx, `SELECT min(created_at), max(created_at) FROM entries`).Scan(&lo, &hi); err != nil {
			return err
		}
		if err := exec(ctx, p, "create entries_by_month", `
			DROP TABLE IF EXISTS entries_by_month;
			CREATE TABLE entries_by_month (LIKE entries INCLUDING DEFAULTS)
				PARTITION BY RANGE (created_at)`); err != nil {
			return err
		}
		for m := time.Date(lo.Year(), lo.Month(), 1, 0, 0, 0, 0, time.UTC); !m.After(hi); m = m.AddDate(0, 1, 0) {
			name := "entries_by_month_" + m.Format("2006_01")
			if _, err := p.Exec(ctx, fmt.Sprintf(`CREATE TABLE %s PARTITION OF entries_by_month
				FOR VALUES FROM ('%s') TO ('%s')`, name, m.Format(time.RFC3339), m.AddDate(0, 1, 0).Format(time.RFC3339))); err != nil {
				return err
			}
		}
		steps := []struct{ what, sql string }{
			{"copy 50M rows", `INSERT INTO entries_by_month SELECT * FROM entries`},
			{"index (account_id, id) incl amount", `CREATE INDEX ON entries_by_month (account_id, id) INCLUDE (amount)`},
			{"index (transaction_id)", `CREATE INDEX ON entries_by_month (transaction_id)`},
			{"vacuum analyze", `VACUUM (ANALYZE) entries_by_month`},
		}
		for _, s := range steps {
			if err := exec(ctx, p, s.what, s.sql); err != nil {
				return err
			}
		}
		return reportSizes(ctx, p)
	})
}

// ---------------------------------------------------------------- explain

type benchQuery struct {
	Name, What string
	SQL        string // {entries} is replaced by the table being tested
	TunedSQL   string // replaces SQL once balance_checkpoints exists
	Args       func(p params) []any
}

type params struct {
	typicalRider, heavyRider, typicalDriver, hot string
	monthStart, monthEnd, dayStart, dayEnd       time.Time
	idemKey                                      string
}

const balanceSQL = `SELECT coalesce(sum(amount), 0) FROM {entries} WHERE account_id = $1`

// The code's balance query after 0004 (ledger.balance).
const checkpointBalanceSQL = `
	SELECT coalesce(cp.balance, 0) + coalesce((
		SELECT sum(e.amount) FROM {entries} e
		WHERE e.account_id = $1 AND e.id > coalesce(cp.last_entry_id, 0)), 0)
	FROM (SELECT 1) one LEFT JOIN balance_checkpoints cp ON cp.account_id = $1`

var queries = []benchQuery{
	{Name: "balance_typical_rider", What: "balance, rider with a typical number of entries",
		SQL: balanceSQL, TunedSQL: checkpointBalanceSQL, Args: func(p params) []any { return []any{p.typicalRider} }},
	{Name: "balance_heavy_rider", What: "balance, the busiest rider",
		SQL: balanceSQL, TunedSQL: checkpointBalanceSQL, Args: func(p params) []any { return []any{p.heavyRider} }},
	{Name: "balance_platform_revenue", What: "balance, platform revenue (in every trip)",
		SQL: balanceSQL, TunedSQL: checkpointBalanceSQL, Args: func(p params) []any { return []any{p.hot} }},
	{Name: "recent_activity_heavy_rider", What: "last 50 entries of the busiest rider",
		SQL:  `SELECT id, amount, created_at FROM {entries} WHERE account_id = $1 ORDER BY id DESC LIMIT 50`,
		Args: func(p params) []any { return []any{p.heavyRider} }},
	{Name: "monthly_statement_driver", What: "one month of a typical driver's entries",
		SQL: `SELECT id, amount, created_at FROM {entries}
			WHERE account_id = $1 AND created_at >= $2 AND created_at < $3 ORDER BY created_at`,
		Args: func(p params) []any { return []any{p.typicalDriver, p.monthStart, p.monthEnd} }},
	{Name: "daily_totals_by_kind", What: "one day's totals per transaction kind (reconciliation)",
		SQL: `SELECT t.kind, count(*), sum(e.amount) FILTER (WHERE e.amount > 0)
			FROM {entries} e JOIN transactions t ON t.id = e.transaction_id
			WHERE e.created_at >= $1 AND e.created_at < $2 GROUP BY t.kind`,
		// Entries have the same created_at as their transaction, so both tables
		// can be filtered by time range (BRIN index on each) and hash-joined.
		TunedSQL: `SELECT t.kind, count(*), sum(e.amount) FILTER (WHERE e.amount > 0)
			FROM {entries} e JOIN transactions t ON t.id = e.transaction_id AND t.created_at = e.created_at
			WHERE e.created_at >= $1 AND e.created_at < $2
			  AND t.created_at >= $1 AND t.created_at < $2 GROUP BY t.kind`,
		Args: func(p params) []any { return []any{p.dayStart, p.dayEnd} }},
	{Name: "idempotency_lookup", What: "transaction by idempotency key (control)",
		SQL:  `SELECT id, kind, created_at FROM transactions WHERE idempotency_key = $1`,
		Args: func(p params) []any { return []any{p.idemKey} }},
}

type result struct {
	Query       string   `json:"query"`
	What        string   `json:"what"`
	MedianMs    float64  `json:"median_ms"`
	MinMs       float64  `json:"min_ms"`
	MaxMs       float64  `json:"max_ms"`
	SharedHit   int64    `json:"shared_hit_blocks"`
	SharedRead  int64    `json:"shared_read_blocks"`
	Rows        int64    `json:"rows"`
	Plan        string   `json:"plan"` // node types, outermost first
	Indexes     []string `json:"indexes"`
	RawPlanJSON any      `json:"raw_plan"`
}

func explain(ctx context.Context, dsn string, args []string) error {
	fs := flag.NewFlagSet("explain", flag.ExitOnError)
	label := fs.String("label", "baseline", "name for this run")
	table := fs.String("table", "entries", "entries table to query")
	runs := fs.Int("runs", 9, "measured runs per query (after 2 warm-ups)")
	outDir := fs.String("out", "out/bench", "where to write <label>.json")
	_ = fs.Parse(args)

	return withPool(ctx, dsn, func(pool *pgxpool.Pool) error {
		p, err := pickParams(ctx, pool, *table)
		if err != nil {
			return err
		}
		var hasCheckpoints bool
		if err := pool.QueryRow(ctx, `SELECT to_regclass('balance_checkpoints') IS NOT NULL`).Scan(&hasCheckpoints); err != nil {
			return err
		}
		var results []result
		for _, q := range queries {
			sql := q.SQL
			if hasCheckpoints && q.TunedSQL != "" {
				sql = q.TunedSQL
			}
			sql = strings.ReplaceAll(sql, "{entries}", *table)
			r, err := measure(ctx, pool, sql, q.Args(p), *runs)
			if err != nil {
				return fmt.Errorf("%s: %w", q.Name, err)
			}
			r.Query, r.What = q.Name, q.What
			results = append(results, r)
			log.Printf("%-30s median %9.3f ms  (min %.3f, max %.3f)  buffers hit %d read %d  %s",
				q.Name, r.MedianMs, r.MinMs, r.MaxMs, r.SharedHit, r.SharedRead, r.Plan)
		}
		if err := os.MkdirAll(*outDir, 0o755); err != nil {
			return err
		}
		b, _ := json.MarshalIndent(map[string]any{
			"label": *label, "table": *table, "runs": *runs, "at": time.Now().UTC(), "results": results,
		}, "", "  ")
		path := filepath.Join(*outDir, *label+".json")
		log.Printf("wrote %s", path)
		return os.WriteFile(path, b, 0o644)
	})
}

// pickParams chooses the accounts the queries run against. The seeder
// picks accounts unevenly, so rider 0 has the most entries; a typical
// account is the median.
func pickParams(ctx context.Context, pool *pgxpool.Pool, table string) (params, error) {
	var p params
	if err := pool.QueryRow(ctx, `SELECT md5('platform_revenue')::uuid::text, md5('r' || 0)::uuid::text,
		md5('r' || 250000)::uuid::text, md5('d' || 50000)::uuid::text`).Scan(
		&p.hot, &p.heavyRider, &p.typicalRider, &p.typicalDriver); err != nil {
		return p, err
	}
	var lo, hi time.Time
	if err := pool.QueryRow(ctx, fmt.Sprintf(`SELECT min(created_at), max(created_at) FROM %s`, table)).Scan(&lo, &hi); err != nil {
		return p, err
	}
	mid := lo.Add(hi.Sub(lo) / 2).UTC()
	p.monthStart = time.Date(mid.Year(), mid.Month(), 1, 0, 0, 0, 0, time.UTC)
	p.monthEnd = p.monthStart.AddDate(0, 1, 0)
	p.dayStart = mid.Truncate(24 * time.Hour)
	p.dayEnd = p.dayStart.Add(24 * time.Hour)
	p.idemKey = "seed:123456"
	return p, nil
}

func measure(ctx context.Context, pool *pgxpool.Pool, sql string, args []any, runs int) (result, error) {
	var r result
	var times []float64
	for i := range runs + 2 {
		var raw []byte
		if err := pool.QueryRow(ctx, "EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) "+sql, args...).Scan(&raw); err != nil {
			return r, err
		}
		var doc []struct {
			Plan          map[string]any `json:"Plan"`
			ExecutionTime float64        `json:"Execution Time"`
			PlanningTime  float64        `json:"Planning Time"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			return r, err
		}
		if i < 2 {
			continue // warm-up
		}
		times = append(times, doc[0].ExecutionTime)
		if i == runs+1 { // describe the last run
			r.RawPlanJSON = doc[0].Plan
			r.SharedHit = int64(num(doc[0].Plan["Shared Hit Blocks"]))
			r.SharedRead = int64(num(doc[0].Plan["Shared Read Blocks"]))
			r.Rows = int64(num(doc[0].Plan["Actual Rows"]))
			var nodes, idx []string
			walk(doc[0].Plan, &nodes, &idx)
			r.Plan = strings.Join(nodes, " > ")
			slices.Sort(idx)
			r.Indexes = slices.Compact(idx)
		}
	}
	slices.Sort(times)
	r.MedianMs, r.MinMs, r.MaxMs = times[len(times)/2], times[0], times[len(times)-1]
	return r, nil
}

func num(v any) float64 {
	f, _ := v.(float64)
	return f
}

// walk lists node types (with the index or relation) in plan order.
func walk(n map[string]any, nodes, idx *[]string) {
	label, _ := n["Node Type"].(string)
	if i, ok := n["Index Name"].(string); ok {
		label += "(" + i + ")"
		*idx = append(*idx, i)
	} else if rel, ok := n["Relation Name"].(string); ok {
		label += "(" + rel + ")"
	}
	if len(*nodes) < 8 && (len(*nodes) == 0 || (*nodes)[len(*nodes)-1] != label) {
		*nodes = append(*nodes, label)
	}
	if kids, ok := n["Plans"].([]any); ok {
		for _, k := range kids {
			if m, ok := k.(map[string]any); ok {
				walk(m, nodes, idx)
			}
		}
	}
}
