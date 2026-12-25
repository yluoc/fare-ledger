package payments_test

// Integration tests: they need DATABASE_URL and REDIS_ADDR, and are skipped
// if those are not set. System accounts (platform revenue etc.) are shared by
// every test and every test process. So tests check them only through the
// legs of their own ledger transactions, never through total balances.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"fareledger/internal/db"
	"fareledger/internal/ledger"
	"fareledger/internal/payments"
	"fareledger/internal/pricing"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

type env struct {
	t      *testing.T
	pool   *pgxpool.Pool
	ledger *ledger.Ledger
	quoter *pricing.Quoter
	cache  *pricing.Cache
	pay    *payments.Service
	region string
	seq    atomic.Int64
}

// setup publishes the example rule from the design doc (base 250, 120/km,
// 30/min, fee 200, min 700, commission 25%) for a new region and sets 1.5x
// surge.
func setup(t *testing.T) *env {
	t.Helper()
	dsn, raddr := os.Getenv("DATABASE_URL"), os.Getenv("REDIS_ADDR")
	if dsn == "" || raddr == "" {
		t.Skip("DATABASE_URL and REDIS_ADDR are required")
	}
	ctx := context.Background()
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = 8 // small on purpose: concurrency tests must not exhaust it
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	rdb := redis.NewClient(&redis.Options{Addr: raddr})
	t.Cleanup(func() { _ = rdb.Close() })

	e := &env{t: t, pool: pool, ledger: ledger.New(pool)}
	e.region = fmt.Sprintf("p%d-%d", time.Now().UnixNano()%1e9, rand.IntN(1e6))
	if _, err := pricing.PublishRule(ctx, pool, pricing.Rule{
		Region: e.region, Currency: "USD", BaseFare: 250, PerKm: 120, PerMinute: 30,
		MinimumFare: 700, BookingFee: 200, MaxSurgeBps: 30000, CommissionBps: 2500,
	}); err != nil {
		t.Fatal(err)
	}
	if err := pricing.CreatePromo(ctx, pool, pricing.Promo{
		Code: e.region + "-20OFF", PercentOffBps: 2000, MaxDiscount: 300, Currency: "USD",
		ValidFrom: time.Now().Add(-time.Hour), ValidUntil: time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	e.cache, err = pricing.NewCache(ctx, pool, quiet)
	if err != nil {
		t.Fatal(err)
	}
	e.quoter = pricing.NewQuoter(e.cache, rdb, quiet)
	e.quoter.KeyPrefix = e.region + ":"
	if err := e.quoter.SetSurge(ctx, e.region, 15000, time.Hour); err != nil {
		t.Fatal(err)
	}
	e.pay = payments.New(pool, e.ledger, e.quoter)
	return e
}

func (e *env) key() string { return fmt.Sprintf("%s-%d", e.region, e.seq.Add(1)) }

func (e *env) promo() string { return e.region + "-20OFF" }

func (e *env) account(kind string) string {
	e.t.Helper()
	a, err := e.ledger.CreateAccount(context.Background(), kind, "USD", false)
	if err != nil {
		e.t.Fatal(err)
	}
	return a.ID
}

func (e *env) wallet(funds int64) string {
	e.t.Helper()
	w := e.account(ledger.KindRiderWallet)
	if funds > 0 {
		e.fund(w, funds)
	}
	return w
}

func (e *env) fund(wallet string, amount int64) {
	e.t.Helper()
	ctx := context.Background()
	clearing, err := e.ledger.CreateAccount(ctx, ledger.KindProcessorClearing, "USD", true)
	if err != nil {
		e.t.Fatal(err)
	}
	if _, err := e.ledger.Post(ctx, ledger.TransferRequest{IdempotencyKey: e.key(), Kind: "topup", Currency: "USD",
		Legs: []ledger.Leg{{AccountID: wallet, Amount: amount}, {AccountID: clearing.ID, Amount: -amount}}}); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) balance(id string) int64 {
	e.t.Helper()
	b, err := e.ledger.Balance(context.Background(), id)
	if err != nil {
		e.t.Fatal(err)
	}
	return b
}

func (e *env) holdOf(c *payments.Charge) int64 { return e.balance(c.HoldAccountID) }

// quote prices the standard test trip: 5.25 km, 15 min, at 1.5x surge.
// Fare 2195; with the promo, discount 300 and total 1895.
func (e *env) quote(rider string, promo bool) *pricing.Quote {
	e.t.Helper()
	req := pricing.QuoteRequest{Region: e.region, DistanceMeters: 5250, DurationSeconds: 900, RiderID: rider}
	if promo {
		req.PromoCode = e.promo()
	}
	q, err := e.quoter.Quote(context.Background(), req)
	if err != nil {
		e.t.Fatal(err)
	}
	return q
}

func (e *env) authorize(q *pricing.Quote, wallet string) (*payments.Charge, error) {
	return e.pay.Authorize(context.Background(), payments.AuthorizeRequest{
		IdempotencyKey: e.key(), QuoteID: q.ID, RiderID: q.RiderID, WalletAccountID: wallet})
}

func (e *env) mustAuthorize(q *pricing.Quote, wallet string) *payments.Charge {
	e.t.Helper()
	c, err := e.authorize(q, wallet)
	if err != nil {
		e.t.Fatal(err)
	}
	return c
}

// legs returns the ledger legs posted under key, by account.
func (e *env) legs(key string) map[string]int64 {
	e.t.Helper()
	rows, err := e.pool.Query(context.Background(), `
		SELECT e.account_id::text, e.amount FROM entries e
		JOIN transactions t ON t.id = e.transaction_id WHERE t.idempotency_key = $1`, key)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var a string
		var amt int64
		if err := rows.Scan(&a, &amt); err != nil {
			e.t.Fatal(err)
		}
		out[a] = amt
	}
	return out
}

func TestAuthorizeCaptureWithPromo(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	w := e.wallet(5000)
	driver := e.account(ledger.KindDriverPayable)

	q := e.quote("rider-1", true)
	if q.Price.Fare != 2195 || q.Price.Discount != 300 || q.Price.Total != 1895 {
		t.Fatalf("quote %+v", q.Price)
	}
	c := e.mustAuthorize(q, w)
	if c.State != payments.StateAuthorized || c.Authorized != 1895 {
		t.Fatalf("charge %+v", c)
	}
	if e.balance(w) != 5000-1895 || e.holdOf(c) != 1895 {
		t.Fatalf("after authorize: wallet %d hold %d", e.balance(w), e.holdOf(c))
	}

	// The trip came in shorter: gross fare 2000. Rider pays 2000 - 300 = 1700
	// and gets 195 of the hold back; commission 25% = 500.
	c, err := e.pay.Capture(ctx, c.ID, driver, 2000)
	if err != nil {
		t.Fatal(err)
	}
	if c.State != payments.StateCaptured || c.CapturedFare != 2000 || c.CapturedAmount != 1700 {
		t.Fatalf("captured %+v", c)
	}
	if e.balance(w) != 5000-1700 || e.holdOf(c) != 0 || e.balance(driver) != 1500 {
		t.Fatalf("after capture: wallet %d hold %d driver %d", e.balance(w), e.holdOf(c), e.balance(driver))
	}
	legs := e.legs("charge:" + c.ID + ":capture")
	var revenue, promo int64
	for acct, amt := range legs {
		switch acct {
		case w, driver, c.HoldAccountID:
		default:
			if amt > 0 {
				revenue = amt
			} else {
				promo = amt
			}
		}
	}
	if revenue != 500 || promo != -300 || len(legs) != 5 {
		t.Fatalf("capture legs %v (revenue %d, promo %d)", legs, revenue, promo)
	}

	// Retrying the same capture does nothing; a different capture is refused.
	again, err := e.pay.Capture(ctx, c.ID, driver, 2000)
	if err != nil || !again.Replayed {
		t.Fatalf("replayed capture: %+v %v", again, err)
	}
	if _, err := e.pay.Capture(ctx, c.ID, driver, 2100); !errors.Is(err, payments.ErrInvalidState) {
		t.Fatalf("different capture: %v", err)
	}
	if _, err := e.pay.Void(ctx, c.ID); !errors.Is(err, payments.ErrInvalidState) {
		t.Fatalf("void after capture: %v", err)
	}
	if e.balance(w) != 5000-1700 || e.balance(driver) != 1500 {
		t.Fatal("retries moved money")
	}
}

func TestAuthorizeIdempotency(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	w := e.wallet(5000)
	q := e.quote("rider-1", false)
	req := payments.AuthorizeRequest{IdempotencyKey: e.key(), QuoteID: q.ID, RiderID: "rider-1", WalletAccountID: w}

	const n = 20
	ids := make([]string, n)
	var fresh atomic.Int32
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, err := e.pay.Authorize(ctx, req)
			if err != nil {
				t.Error(err)
				return
			}
			ids[i] = c.ID
			if !c.Replayed {
				fresh.Add(1)
			}
		}()
	}
	wg.Wait()
	if fresh.Load() != 1 {
		t.Fatalf("%d fresh authorizations, want 1", fresh.Load())
	}
	for _, id := range ids {
		if id != ids[0] {
			t.Fatal("callers saw different charges")
		}
	}
	if e.balance(w) != 5000-q.Price.Total {
		t.Fatalf("wallet %d", e.balance(w))
	}

	q2 := e.quote("rider-1", false)
	req.QuoteID = q2.ID
	if _, err := e.pay.Authorize(ctx, req); !errors.Is(err, ledger.ErrIdempotencyConflict) {
		t.Fatalf("same key, other quote: %v", err)
	}
}

// Different keys racing for one quote: exactly one charge.
func TestQuoteChargedOnce(t *testing.T) {
	e := setup(t)
	w := e.wallet(50000)
	q := e.quote("rider-1", false)
	var ok, used atomic.Int32
	var wg sync.WaitGroup
	for range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := e.authorize(q, w)
			switch {
			case err == nil:
				ok.Add(1)
			case errors.Is(err, payments.ErrQuoteUsed):
				used.Add(1)
			default:
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if ok.Load() != 1 || used.Load() != 9 {
		t.Fatalf("ok=%d used=%d, want 1/9", ok.Load(), used.Load())
	}
	if e.balance(w) != 50000-q.Price.Total {
		t.Fatalf("wallet %d", e.balance(w))
	}
}

// A failed authorization leaves nothing behind: no charge, no promo
// redemption, and the quote can still be used once the wallet is funded.
func TestInsufficientFundsIsAtomic(t *testing.T) {
	e := setup(t)
	w := e.wallet(100)
	q := e.quote("rider-1", true)
	if _, err := e.authorize(q, w); !errors.Is(err, ledger.ErrInsufficientFunds) {
		t.Fatalf("got %v", err)
	}
	e.fund(w, 5000)
	c := e.mustAuthorize(q, w)
	if c.Authorized != 1895 || e.balance(w) != 5100-1895 {
		t.Fatalf("charge %+v wallet %d", c, e.balance(w))
	}
}

func TestPromoOncePerRiderUntilVoided(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	w := e.wallet(10000)
	first := e.mustAuthorize(e.quote("rider-1", true), w)
	if _, err := e.authorize(e.quote("rider-1", true), w); !errors.Is(err, payments.ErrPromoRedeemed) {
		t.Fatalf("second redemption: %v", err)
	}
	// Another rider may use it.
	e.mustAuthorize(e.quote("rider-2", true), e.wallet(5000))

	voided, err := e.pay.Void(ctx, first.ID)
	if err != nil || voided.State != payments.StateVoided {
		t.Fatalf("void: %+v %v", voided, err)
	}
	if e.balance(w) != 10000 || e.holdOf(first) != 0 {
		t.Fatalf("after void: wallet %d hold %d", e.balance(w), e.holdOf(first))
	}
	if again, err := e.pay.Void(ctx, first.ID); err != nil || !again.Replayed {
		t.Fatalf("repeat void: %+v %v", again, err)
	}
	e.mustAuthorize(e.quote("rider-1", true), w) // promo is available again
}

func TestCaptureLimits(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	c := e.mustAuthorize(e.quote("rider-1", true), e.wallet(5000))
	driver := e.account(ledger.KindDriverPayable)
	// Gross 2196 + 300 discount: rider would owe 2196 > 1895 authorized.
	if _, err := e.pay.Capture(ctx, c.ID, driver, 2196+300); !errors.Is(err, payments.ErrCaptureExceedsAuthorization) {
		t.Fatalf("over-capture: %v", err)
	}
	if _, err := e.pay.Capture(ctx, c.ID, e.wallet(0), 0); !errors.Is(err, ledger.ErrInvalidRequest) {
		t.Fatalf("capture to a wallet: %v", err)
	}
	// A tiny final fare: the discount shrinks so the rider still pays 1.
	c, err := e.pay.Capture(ctx, c.ID, driver, 50)
	if err != nil || c.CapturedAmount != 1 {
		t.Fatalf("small capture: %+v %v", c, err)
	}
}

// Capture and void run at the same time on the same charges. Each charge must
// end in exactly one final state, every hold must be empty, and the wallet
// must have paid exactly for the captured ones.
func TestCaptureVoidRace(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	w := e.wallet(100000)
	driver := e.account(ledger.KindDriverPayable)
	var charges []*payments.Charge
	for range 10 {
		charges = append(charges, e.mustAuthorize(e.quote("rider-1", false), w))
	}
	var wg sync.WaitGroup
	for i, c := range charges {
		for j := range 3 { // 3 captures and 3 voids per charge
			wg.Add(2)
			go func() {
				defer wg.Done()
				if _, err := e.pay.Capture(ctx, c.ID, driver, 0); err != nil && !errors.Is(err, payments.ErrInvalidState) {
					t.Error(err)
				}
			}()
			go func() {
				defer wg.Done()
				// Even charges: captures and voids start together. Capture
				// reads accounts before it locks the charge, so the void
				// usually wins there. Odd charges: voids start late (captures
				// take 30-50 ms here, waiting in line for an 8-connection
				// pool), so the three captures race each other and the voids
				// must be refused. Together they test both end states.
				if i%2 == 1 {
					time.Sleep(150*time.Millisecond + time.Duration(j)*10*time.Millisecond)
				}
				if _, err := e.pay.Void(ctx, c.ID); err != nil && !errors.Is(err, payments.ErrInvalidState) {
					t.Error(err)
				}
			}()
		}
	}
	wg.Wait()
	var paid int64
	captured := 0
	for _, c := range charges {
		got, err := e.pay.Get(ctx, c.ID)
		if err != nil {
			t.Fatal(err)
		}
		switch got.State {
		case payments.StateCaptured:
			captured++
			paid += got.CapturedAmount
		case payments.StateVoided:
		default:
			t.Fatalf("charge %s left %s", c.ID, got.State)
		}
		if e.holdOf(got) != 0 {
			t.Fatalf("hold not empty: %d", e.holdOf(got))
		}
	}
	if e.balance(w) != 100000-paid {
		t.Fatalf("wallet %d, want %d", e.balance(w), 100000-paid)
	}
	if captured == 0 || captured == len(charges) {
		t.Fatalf("%d of %d captured: the race only exercised one outcome", captured, len(charges))
	}
	t.Logf("%d captured, %d voided", captured, len(charges)-captured)
}

// 20 concurrent refunds of 100 against 1700 paid: exactly 17 succeed.
func TestConcurrentRefundsNeverExceedCapture(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	w := e.wallet(5000)
	c := e.mustAuthorize(e.quote("rider-1", true), w)
	c, err := e.pay.Capture(ctx, c.ID, e.account(ledger.KindDriverPayable), 2000)
	if err != nil {
		t.Fatal(err)
	}
	var ok, over atomic.Int32
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := e.pay.Refund(ctx, c.ID, e.key(), 100)
			switch {
			case err == nil:
				ok.Add(1)
			case errors.Is(err, payments.ErrRefundExceedsCapture):
				over.Add(1)
			default:
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	got, _ := e.pay.Get(ctx, c.ID)
	if ok.Load() != 17 || got.Refunded != 1700 || e.balance(w) != 5000 {
		t.Fatalf("ok=%d refunded=%d wallet=%d, want 17/1700/5000", ok.Load(), got.Refunded, e.balance(w))
	}
}

func TestRefundIdempotency(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	w := e.wallet(5000)
	c := e.mustAuthorize(e.quote("rider-1", false), w)
	if _, err := e.pay.Refund(ctx, c.ID, e.key(), 10); !errors.Is(err, payments.ErrInvalidState) {
		t.Fatalf("refund before capture: %v", err)
	}
	if _, err := e.pay.Capture(ctx, c.ID, e.account(ledger.KindDriverPayable), 0); err != nil {
		t.Fatal(err)
	}
	k := e.key()
	r1, err := e.pay.Refund(ctx, c.ID, k, 250)
	if err != nil {
		t.Fatal(err)
	}
	r2, err := e.pay.Refund(ctx, c.ID, k, 250)
	if err != nil || !r2.Replayed || r2.ID != r1.ID {
		t.Fatalf("replay: %+v %v", r2, err)
	}
	if _, err := e.pay.Refund(ctx, c.ID, k, 251); !errors.Is(err, ledger.ErrIdempotencyConflict) {
		t.Fatalf("same key, other amount: %v", err)
	}
	got, _ := e.pay.Get(ctx, c.ID)
	if got.Refunded != 250 {
		t.Fatalf("refunded %d", got.Refunded)
	}
}

// Concurrent payouts can't take a driver below zero.
func TestPayoutsNeverOverdraw(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	driver := e.account(ledger.KindDriverPayable)
	c := e.mustAuthorize(e.quote("rider-1", false), e.wallet(5000))
	if _, err := e.pay.Capture(ctx, c.ID, driver, 2000); err != nil { // driver earns 1500
		t.Fatal(err)
	}
	var ok atomic.Int32
	var wg sync.WaitGroup
	for range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := e.pay.Payout(ctx, e.key(), driver, 400)
			if err == nil {
				ok.Add(1)
			} else if !errors.Is(err, ledger.ErrInsufficientFunds) {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if ok.Load() != 3 || e.balance(driver) != 300 {
		t.Fatalf("payouts %d, driver %d; want 3 and 300", ok.Load(), e.balance(driver))
	}
}

func TestExpiredQuoteCannotBeCharged(t *testing.T) {
	e := setup(t)
	e.quoter.QuoteTTL = 300 * time.Millisecond
	q := e.quote("rider-1", false)
	time.Sleep(500 * time.Millisecond)
	if _, err := e.authorize(q, e.wallet(5000)); !errors.Is(err, pricing.ErrQuoteNotFound) {
		t.Fatalf("got %v", err)
	}
	if _, err := e.authorize(e.quote("rider-1", false), e.wallet(5000)); err != nil {
		t.Fatal(err)
	}
	q = e.quote("rider-1", false)
	if _, err := e.pay.Authorize(context.Background(), payments.AuthorizeRequest{
		IdempotencyKey: e.key(), QuoteID: q.ID, RiderID: "someone-else", WalletAccountID: e.wallet(5000),
	}); !errors.Is(err, ledger.ErrInvalidRequest) {
		t.Fatalf("other rider's quote: %v", err)
	}
}

// Captures spread over the revenue shards; a refund debits the same shard
// its capture credited; the shards add up to the platform total.
func TestRevenueShards(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	driver := e.account(ledger.KindDriverPayable)
	before, err := e.pay.PlatformBalance(ctx, ledger.KindPlatformRevenue, "USD")
	if err != nil {
		t.Fatal(err)
	}
	shards := map[string]bool{}
	var commission int64
	var first *payments.Charge
	for i := range 12 {
		c := e.mustAuthorize(e.quote("rider-1", false), e.wallet(5000))
		c, err := e.pay.Capture(ctx, c.ID, driver, 0)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			first = c
		}
		commission += pricing.Commission(c.CapturedFare, 2500)
		for acct, amt := range e.legs("charge:" + c.ID + ":capture") {
			if amt == pricing.Commission(c.CapturedFare, 2500) && acct != driver {
				shards[acct] = true
			}
		}
	}
	if len(shards) < 3 {
		t.Fatalf("12 captures used %d revenue shards", len(shards))
	}
	r, err := e.pay.Refund(ctx, first.ID, e.key(), 100)
	if err != nil {
		t.Fatal(err)
	}
	_ = r
	var capShard, refundShard string
	for acct, amt := range e.legs("charge:" + first.ID + ":capture") {
		if amt == pricing.Commission(first.CapturedFare, 2500) {
			capShard = acct
		}
	}
	rows, _ := e.pool.Query(ctx, `SELECT e.account_id::text FROM refunds r JOIN entries e
		ON e.transaction_id = r.ledger_transaction_id WHERE r.charge_id = $1::text::uuid AND e.amount < 0`, first.ID)
	for rows.Next() {
		_ = rows.Scan(&refundShard)
	}
	rows.Close()
	if capShard == "" || capShard != refundShard {
		t.Fatalf("capture credited %q, refund debited %q", capShard, refundShard)
	}
	after, err := e.pay.PlatformBalance(ctx, ledger.KindPlatformRevenue, "USD")
	if err != nil {
		t.Fatal(err)
	}
	// Other test processes may capture at the same time, so only check that our
	// own captures and refund are included (>=), not an exact total.
	if after-before < commission-100 {
		t.Fatalf("platform revenue grew by %d, our captures alone added %d", after-before, commission-100)
	}
}
