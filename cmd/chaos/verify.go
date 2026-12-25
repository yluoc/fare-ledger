package main

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/sr"

	"fareledger/internal/events"
	"fareledger/internal/pricing"
)

// Check is one invariant and the evidence (examples) that break it.
type Check struct {
	Name       string   `json:"name"`
	Claim      string   `json:"claim"`
	Violations int      `json:"violations"`
	Examples   []string `json:"examples,omitempty"`
}

func (c *Check) fail(format string, args ...any) {
	c.Violations++
	if len(c.Examples) < 5 {
		c.Examples = append(c.Examples, fmt.Sprintf(format, args...))
	}
}

type Report struct {
	At     time.Time      `json:"at"`
	Run    string         `json:"run"`
	Pass   bool           `json:"pass"`
	Checks []*Check       `json:"checks"`
	Stats  map[string]any `json:"stats"`
}

type dbCharge struct {
	id, state, wallet, driver         string
	authorized, capturedAmt, captured int64
	commissionBps                     int32
}

func verify(args []string) (bool, error) {
	fs := flag.NewFlagSet("verify", flag.ExitOnError)
	in := fs.String("client", "client.jsonl", "client log from the workload")
	out := fs.String("out", "", "write the JSON report here")
	drainWait := fs.Duration("drain-wait", 2*time.Minute, "how long to wait for relay and projector to catch up")
	_ = fs.Parse(args)
	ctx := context.Background()

	setup, trips, err := readLog(*in)
	if err != nil {
		return false, err
	}
	pool, err := pgxpool.New(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		return false, err
	}
	defer pool.Close()

	r := &Report{At: time.Now().UTC(), Run: setup.Run, Stats: map[string]any{}}
	check := func(name, claim string) *Check {
		c := &Check{Name: name, Claim: claim}
		r.Checks = append(r.Checks, c)
		return c
	}

	// Let the relay publish everything and the projector apply it.
	drained, waited, err := waitDrained(ctx, pool, *drainWait)
	if err != nil {
		return false, err
	}
	r.Stats["drain_wait_s"] = waited.Seconds()

	// ---------------------------------------------------------------- DB state
	charges := map[string]dbCharge{} // by idempotency key
	rows, err := pool.Query(ctx, `SELECT idempotency_key, id::text, state, wallet_account_id::text,
		coalesce(driver_account_id::text, ''), authorized_amount, coalesce(captured_amount, 0),
		coalesce(captured_fare, 0), commission_bps
		FROM charges WHERE wallet_account_id = ANY($1::text[]::uuid[])`, setup.Wallets)
	if err != nil {
		return false, err
	}
	for rows.Next() {
		var k string
		var c dbCharge
		if err := rows.Scan(&k, &c.id, &c.state, &c.wallet, &c.driver, &c.authorized,
			&c.capturedAmt, &c.captured, &c.commissionBps); err != nil {
			return false, err
		}
		charges[k] = c
	}
	if rows.Err() != nil {
		return false, rows.Err()
	}
	refunds, err := keyedAmounts(ctx, pool, `SELECT r.idempotency_key, r.amount FROM refunds r
		JOIN charges c ON c.id = r.charge_id WHERE c.wallet_account_id = ANY($1::text[]::uuid[])`, setup.Wallets)
	if err != nil {
		return false, err
	}
	payouts, err := keyedAmounts(ctx, pool, `SELECT substr(t.idempotency_key, 8), -e.amount
		FROM transactions t JOIN entries e ON e.transaction_id = t.id
		WHERE t.kind = 'payout' AND e.account_id = ANY($1::text[]::uuid[])`, setup.Drivers)
	if err != nil {
		return false, err
	}
	balances, err := keyedAmounts(ctx, pool, `SELECT a, coalesce((SELECT sum(amount) FROM entries WHERE account_id = a::uuid), 0)::bigint
		FROM unnest($1::text[]) a`, append(append([]string{}, setup.Wallets...), setup.Drivers...))
	if err != nil {
		return false, err
	}
	holds, err := keyedAmounts(ctx, pool, `SELECT h.wallet_account_id::text,
		coalesce((SELECT sum(amount) FROM entries WHERE account_id = h.hold_account_id), 0)::bigint
		FROM wallet_holds h WHERE h.wallet_account_id = ANY($1::text[]::uuid[])`, setup.Wallets)
	if err != nil {
		return false, err
	}

	// ------------------------------------------- what the client thinks vs database
	lost := check("acknowledged_writes_durable",
		"every call the client saw succeed is in the database with the same values")
	falseNeg := check("rejections_are_final",
		"a call the server rejected left no trace")
	phantom := check("no_phantom_charges",
		"every charge on the run's wallets belongs to a trip the client attempted")
	inLog := map[string]bool{}
	stats := map[string]int{}
	var maxOutage int64
	for _, t := range trips {
		inLog[t.Key] = true
		stats["trips"]++
		for _, o := range []struct {
			step string
			o    Outcome
		}{{"quote", t.Quote}, {"authorize", t.Authorize}, {"settle", t.Settle}, {"refund", t.Refund}, {"payout", t.Payout}} {
			if o.o.Result != "" {
				stats[o.step+"_"+o.o.Result]++
				stats["attempts"] += o.o.Attempts
				maxOutage = max(maxOutage, o.o.OutageMs)
			}
		}
		c, exists := charges[t.Key]
		switch t.Authorize.Result {
		case "ok":
			if !exists {
				lost.fail("trip %s: authorize acked (charge %s) but no charge in DB", t.Key, t.ChargeID)
				continue
			}
			if c.id != t.ChargeID || c.authorized != t.Amount {
				lost.fail("trip %s: client has %s/%d, DB has %s/%d", t.Key, t.ChargeID, t.Amount, c.id, c.authorized)
			}
		case "rejected":
			if exists {
				falseNeg.fail("trip %s: authorize rejected (%s) but charge %s exists", t.Key, t.Authorize.Reason, c.id)
			}
		}
		if t.Settle.Result == "ok" && exists {
			want := map[string]string{"capture": "captured", "void": "voided"}[t.Action]
			if c.state != want {
				lost.fail("trip %s: %s acked, DB state %s", t.Key, t.Action, c.state)
			} else if t.Action == "capture" && c.capturedAmt != t.CapturedAmt {
				lost.fail("trip %s: captured %d acked, DB has %d", t.Key, t.CapturedAmt, c.capturedAmt)
			}
		}
		for _, side := range []struct {
			what, key string
			amt       int64
			o         Outcome
			db        map[string]int64
		}{{"refund", t.RefundKey, t.RefundAmt, t.Refund, refunds}, {"payout", t.PayoutKey, t.PayoutAmt, t.Payout, payouts}} {
			if side.key == "" {
				continue
			}
			got, ok := side.db[side.key]
			switch {
			case side.o.Result == "ok" && (!ok || got != side.amt):
				lost.fail("%s %s: acked %d, DB has %d (present=%v)", side.what, side.key, side.amt, got, ok)
			case side.o.Result == "rejected" && ok:
				falseNeg.fail("%s %s: rejected (%s) but present", side.what, side.key, side.o.Reason)
			}
		}
		if t.Settle.Result == "unknown" || t.Authorize.Result == "unknown" {
			stats["trips_unresolved"]++
		}
	}
	for k, c := range charges {
		if !inLog[k] {
			phantom.fail("charge %s (key %s, %s) not in the client log", c.id, k, c.state)
		}
	}

	// --------------------------------------------------------------- the money
	// Expected balances are computed from the charges/refunds/payouts rows
	// with the fare formula. They do not use the ledger entries they are
	// compared against.
	double := check("no_double_charges",
		"each wallet's ledger balance = funding - captured - open holds + refunds")
	held := check("holds_match_open_charges",
		"each hold account holds exactly the open (authorized) charges")
	drivers := check("drivers_paid_exactly",
		"each driver's balance = sum of (fare - commission) over captures - payouts")
	wantWallet, wantHold, wantDriver := map[string]int64{}, map[string]int64{}, map[string]int64{}
	for _, w := range setup.Wallets {
		wantWallet[w] = setup.Funding
	}
	refundByCharge := map[string]int64{}
	{
		rows, err := pool.Query(ctx, `SELECT charge_id::text, sum(amount)::bigint FROM refunds GROUP BY 1`)
		if err != nil {
			return false, err
		}
		for rows.Next() {
			var id string
			var n int64
			if err := rows.Scan(&id, &n); err != nil {
				return false, err
			}
			refundByCharge[id] = n
		}
	}
	for _, c := range charges {
		switch c.state {
		case "authorized":
			wantWallet[c.wallet] -= c.authorized
			wantHold[c.wallet] += c.authorized
		case "captured":
			wantWallet[c.wallet] += -c.capturedAmt + refundByCharge[c.id]
			wantDriver[c.driver] += c.captured - pricing.Commission(c.captured, c.commissionBps)
		}
	}
	for i, d := range setup.Drivers {
		for k, amt := range payouts {
			if strings.HasPrefix(k, fmt.Sprintf("chaos-%s-%d-", setup.Run, i)) {
				wantDriver[d] -= amt
			}
		}
	}
	for _, w := range setup.Wallets {
		if got := balances[w]; got != wantWallet[w] {
			double.fail("wallet %s: ledger %d, expected %d (diff %+d)", w, got, wantWallet[w], got-wantWallet[w])
		}
		if got := holds[w]; got != wantHold[w] {
			held.fail("wallet %s: hold %d, open charges %d", w, got, wantHold[w])
		}
	}
	for _, d := range setup.Drivers {
		if got := balances[d]; got != wantDriver[d] {
			drivers.fail("driver %s: ledger %d, expected %d", d, got, wantDriver[d])
		}
		if balances[d] < 0 {
			drivers.fail("driver %s overpaid: balance %d", d, balances[d])
		}
	}

	// ---------------------------------------------------------- ledger as a whole
	books := check("books_balance", "all entries sum to 0 and every transaction sums to 0")
	var total, unbalanced int64
	if err := pool.QueryRow(ctx, `SELECT coalesce(sum(amount), 0)::bigint FROM entries`).Scan(&total); err != nil {
		return false, err
	}
	if total != 0 {
		books.fail("entries sum to %d", total)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM (SELECT transaction_id FROM entries
		GROUP BY transaction_id, currency HAVING sum(amount) <> 0) x`).Scan(&unbalanced); err != nil {
		return false, err
	}
	if unbalanced != 0 {
		books.fail("%d unbalanced transactions", unbalanced)
	}

	// ------------------------------------------------------------ events
	outboxC := check("outbox_drained", "every outbox row was published once the faults stopped")
	if !drained.outboxDone {
		outboxC.fail("%d outbox rows still unpublished after %s", drained.pending, *drainWait)
	}
	proj := check("projection_matches_ledger",
		"the projector applied every entry exactly once, and nothing that is not in the ledger")
	if drained.missing > 0 {
		proj.fail("%d entries never applied by the projector", drained.missing)
	}
	var phantomApplied, mismatched int64
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM projector_applied_entries p
		WHERE NOT EXISTS (SELECT 1 FROM entries e WHERE e.id = p.entry_id)`).Scan(&phantomApplied); err != nil {
		return false, err
	}
	if phantomApplied > 0 {
		proj.fail("%d applied entry IDs do not exist in the ledger", phantomApplied)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM
		(SELECT account_id, sum(amount) s FROM entries GROUP BY 1) e
		FULL JOIN balance_projection p USING (account_id)
		WHERE coalesce(e.s, 0) <> coalesce(p.balance, 0)`).Scan(&mismatched); err != nil {
		return false, err
	}
	if mismatched > 0 {
		proj.fail("%d accounts where projection != ledger", mismatched)
	}

	wire := check("kafka_has_no_phantom_events", "every event on the topic is an entry that exists in the ledger")
	complete := check("kafka_has_every_entry", "every ledger entry is on the topic (none lost by the broker)")
	k, err := scanKafka(ctx)
	if err != nil {
		wire.fail("could not read the topic: %v", err)
		complete.fail("could not read the topic: %v", err)
	} else {
		var ids []int64
		for id := range k.ids {
			ids = append(ids, id)
		}
		var missingOnLedger int64
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM unnest($1::bigint[]) i
			WHERE NOT EXISTS (SELECT 1 FROM entries WHERE id = i)`, ids).Scan(&missingOnLedger); err != nil {
			return false, err
		}
		if missingOnLedger > 0 {
			wire.fail("%d entry IDs on the topic are not in the ledger", missingOnLedger)
		}
		var missingOnTopic int64
		if err := pool.QueryRow(ctx, `SELECT count(*) FROM entries e
			LEFT JOIN unnest($1::bigint[]) AS k(id) ON k.id = e.id WHERE k.id IS NULL`, ids).Scan(&missingOnTopic); err != nil {
			return false, err
		}
		if missingOnTopic > 0 {
			complete.fail("%d ledger entries are not on the topic", missingOnTopic)
		}
		r.Stats["kafka_records"] = k.records
		r.Stats["kafka_distinct_entries"] = len(k.ids)
		r.Stats["kafka_duplicates"] = k.records - int64(len(k.ids))
	}

	for k, v := range stats {
		r.Stats[k] = v
	}
	r.Stats["max_outage_ms"] = maxOutage
	var open int
	for _, c := range charges {
		if c.state == "authorized" {
			open++
		}
	}
	r.Stats["charges"] = len(charges)
	r.Stats["charges_left_authorized"] = open

	r.Pass = true
	for _, c := range r.Checks {
		if c.Violations > 0 {
			r.Pass = false
		}
	}
	printReport(r)
	if *out != "" {
		b, _ := json.MarshalIndent(r, "", "  ")
		if err := os.WriteFile(*out, append(b, '\n'), 0o644); err != nil {
			return false, err
		}
	}
	return r.Pass, nil
}

func readLog(path string) (Setup, []Trip, error) {
	var setup Setup
	var trips []Trip
	f, err := os.Open(path)
	if err != nil {
		return setup, nil, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		var head struct{ Type string }
		if err := json.Unmarshal(sc.Bytes(), &head); err != nil {
			return setup, nil, err
		}
		switch head.Type {
		case "setup":
			err = json.Unmarshal(sc.Bytes(), &setup)
		case "trip":
			var t Trip
			err = json.Unmarshal(sc.Bytes(), &t)
			trips = append(trips, t)
		}
		if err != nil {
			return setup, nil, err
		}
	}
	if setup.Run == "" {
		return setup, nil, fmt.Errorf("%s has no setup line", path)
	}
	return setup, trips, sc.Err()
}

func keyedAmounts(ctx context.Context, pool *pgxpool.Pool, sql string, arg any) (map[string]int64, error) {
	rows, err := pool.Query(ctx, sql, arg)
	if err != nil {
		return nil, err
	}
	m := map[string]int64{}
	defer rows.Close()
	for rows.Next() {
		var k string
		var v int64
		if err := rows.Scan(&k, &v); err != nil {
			return nil, err
		}
		m[k] += v
	}
	return m, rows.Err()
}

type drainState struct {
	outboxDone       bool
	pending, missing int64
}

func waitDrained(ctx context.Context, pool *pgxpool.Pool, limit time.Duration) (drainState, time.Duration, error) {
	start := time.Now()
	for {
		var s drainState
		err := pool.QueryRow(ctx, `SELECT
			(SELECT count(*) FROM outbox WHERE published_at IS NULL),
			(SELECT count(*) FROM entries e WHERE NOT EXISTS
				(SELECT 1 FROM projector_applied_entries p WHERE p.entry_id = e.id))`).Scan(&s.pending, &s.missing)
		if err != nil {
			return s, 0, err
		}
		s.outboxDone = s.pending == 0
		if (s.outboxDone && s.missing == 0) || time.Since(start) > limit {
			return s, time.Since(start), nil
		}
		time.Sleep(2 * time.Second)
	}
}

type kafkaScan struct {
	records int64
	ids     map[int64]bool
}

// scanKafka reads the whole entry topic once, from the start to the current
// end offsets.
func scanKafka(ctx context.Context) (kafkaScan, error) {
	ks := kafkaScan{ids: map[int64]bool{}}
	brokers := strings.Split(env("KAFKA_BROKERS", "localhost:29092"), ",")
	reg, err := sr.NewClient(sr.URLs(env("SCHEMA_REGISTRY_URL", "http://localhost:28081")))
	if err != nil {
		return ks, err
	}
	codec, err := events.Register(ctx, reg, events.Subject(events.EntryPostedTopic))
	if err != nil {
		return ks, err
	}
	admin, err := kgo.NewClient(kgo.SeedBrokers(brokers...))
	if err != nil {
		return ks, err
	}
	ends, err := kadm.NewClient(admin).ListEndOffsets(ctx, events.EntryPostedTopic)
	admin.Close()
	if err != nil {
		return ks, err
	}
	remaining := map[int32]int64{}
	ends.Each(func(o kadm.ListedOffset) {
		if o.Offset > 0 {
			remaining[o.Partition] = o.Offset
		}
	})
	cl, err := kgo.NewClient(kgo.SeedBrokers(brokers...), kgo.ConsumeTopics(events.EntryPostedTopic),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()))
	if err != nil {
		return ks, err
	}
	defer cl.Close()
	cctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	for len(remaining) > 0 {
		fetches := cl.PollFetches(cctx)
		if cctx.Err() != nil {
			return ks, fmt.Errorf("topic scan timed out with %d partitions unread", len(remaining))
		}
		fetches.EachRecord(func(rec *kgo.Record) {
			ks.records++
			if ev, err := codec.Decode(rec.Value); err == nil {
				ks.ids[ev.GetEntryId()] = true
			}
			if end, ok := remaining[rec.Partition]; ok && rec.Offset+1 >= end {
				delete(remaining, rec.Partition)
			}
		})
	}
	return ks, nil
}

func printReport(r *Report) {
	verdict := "PASS"
	if !r.Pass {
		verdict = "FAIL"
	}
	fmt.Printf("\nchaos verify, run %s: %s\n\n", r.Run, verdict)
	for _, c := range r.Checks {
		mark := "ok  "
		if c.Violations > 0 {
			mark = "FAIL"
		}
		fmt.Printf("  %s %-30s %s\n", mark, c.Name, c.Claim)
		for _, e := range c.Examples {
			fmt.Printf("         - %s\n", e)
		}
		if c.Violations > len(c.Examples) {
			fmt.Printf("         ... %d in all\n", c.Violations)
		}
	}
	keys := make([]string, 0, len(r.Stats))
	for k := range r.Stats {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	fmt.Println()
	for _, k := range keys {
		fmt.Printf("  %-28s %v\n", k, r.Stats[k])
	}
}
