package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math/rand/v2"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	farev1 "fareledger/gen/fare/v1"
	"fareledger/internal/ledger"
)

const (
	region     = "chaos"
	currency   = "USD"
	walletFund = 100_000_00 // $100k each: no trip in a run can fail for not enough money
)

// Outcome is what the client concluded about one call.
type Outcome struct {
	Result   string `json:"result"`           // ok | rejected | unknown | skipped
	Reason   string `json:"reason,omitempty"` // ErrorInfo reason or gRPC code for rejected/unknown
	Attempts int    `json:"attempts"`
	// Longest run of failed attempts in a row, that is, the outage this call
	// survived.
	OutageMs int64 `json:"outage_ms,omitempty"`
}

// Trip is one line of the client log.
type Trip struct {
	Type      string  `json:"type"` // "trip"
	Key       string  `json:"key"`  // authorize idempotency key
	Worker    int     `json:"worker"`
	Wallet    string  `json:"wallet"`
	Driver    string  `json:"driver"`
	Quote     Outcome `json:"quote"`
	QuoteID   string  `json:"quote_id,omitempty"`
	Authorize Outcome `json:"authorize"`
	ChargeID  string  `json:"charge_id,omitempty"`
	Amount    int64   `json:"authorized_amount,omitempty"`
	// Final step: capture or void.
	Action      string  `json:"action,omitempty"`
	Settle      Outcome `json:"settle"`
	CapturedAmt int64   `json:"captured_amount,omitempty"`
	RefundKey   string  `json:"refund_key,omitempty"`
	RefundAmt   int64   `json:"refund_amount,omitempty"`
	Refund      Outcome `json:"refund"`
	PayoutKey   string  `json:"payout_key,omitempty"`
	PayoutAmt   int64   `json:"payout_amount,omitempty"`
	Payout      Outcome `json:"payout"`
	Start       int64   `json:"start_unix_ms"`
	End         int64   `json:"end_unix_ms"`
}

// Setup is the first line of the client log.
type Setup struct {
	Type    string   `json:"type"` // "setup"
	Run     string   `json:"run"`
	Wallets []string `json:"wallets"`
	Drivers []string `json:"drivers"`
	Funding int64    `json:"funding_per_wallet"`
}

func workload(args []string) error {
	fs := flag.NewFlagSet("workload", flag.ExitOnError)
	out := fs.String("out", "client.jsonl", "client log")
	duration := fs.Duration("duration", 90*time.Second, "how long to start new trips")
	workers := fs.Int("workers", 24, "concurrent clients, each with its own wallet and driver")
	budget := fs.Duration("retry-budget", 90*time.Second, "give up on a call after this long")
	_ = fs.Parse(args)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	pool, err := pgxpool.New(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		return err
	}
	defer pool.Close()
	cc, err := grpc.NewClient(env("FARE_ADDR", "localhost:9090"),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return err
	}
	defer cc.Close()
	c := &client{
		fare:   farev1.NewFareServiceClient(cc),
		pay:    farev1.NewPaymentsServiceClient(cc),
		budget: *budget,
	}

	// Setup calls the ledger directly: accounts and top-ups are not what this
	// test is about, and they must exist before the faults start.
	run := fmt.Sprintf("%x", rand.Uint32())
	l := ledger.New(pool)
	setup := Setup{Type: "setup", Run: run, Funding: walletFund}
	clearing, err := l.CreateAccount(ctx, ledger.KindProcessorClearing, currency, true)
	if err != nil {
		return fmt.Errorf("setup: %w", err)
	}
	for w := range *workers {
		wa, err := l.CreateAccount(ctx, ledger.KindRiderWallet, currency, false)
		if err != nil {
			return err
		}
		da, err := l.CreateAccount(ctx, ledger.KindDriverPayable, currency, false)
		if err != nil {
			return err
		}
		if _, err := l.Post(ctx, ledger.TransferRequest{
			IdempotencyKey: fmt.Sprintf("chaos-%s-fund-%d", run, w), Kind: "topup", Currency: currency,
			Legs: []ledger.Leg{{AccountID: wa.ID, Amount: walletFund}, {AccountID: clearing.ID, Amount: -walletFund}},
		}); err != nil {
			return err
		}
		setup.Wallets = append(setup.Wallets, wa.ID)
		setup.Drivers = append(setup.Drivers, da.ID)
	}
	if o := c.do(ctx, func(ctx context.Context) error {
		_, err := c.fare.PublishPricingRule(ctx, &farev1.PublishPricingRuleRequest{Rule: &farev1.PricingRule{
			Region: region, Currency: currency, BaseFare: 250, PerKm: 120, PerMinute: 30,
			MinimumFare: 700, BookingFee: 200, MaxSurgeBps: 30000, CommissionBps: 2500,
		}})
		return err
	}); o.Result != "ok" {
		return fmt.Errorf("publish rule: %s %s", o.Result, o.Reason)
	}

	f, err := os.Create(*out)
	if err != nil {
		return err
	}
	defer f.Close()
	var mu sync.Mutex
	enc := json.NewEncoder(f)
	write := func(v any) {
		mu.Lock()
		defer mu.Unlock()
		_ = enc.Encode(v)
	}
	write(setup)
	fmt.Println("setup done") // chaos/run.sh starts the faults after this line

	deadline := time.Now().Add(*duration)
	var wg sync.WaitGroup
	var trips, failed int64
	var cmu sync.Mutex
	for w := range *workers {
		wg.Go(func() {
			rng := rand.New(rand.NewPCG(uint64(w), uint64(time.Now().UnixNano())))
			earned := int64(0) // driver earnings the client is sure of, minus payouts asked for
			for n := 0; time.Now().Before(deadline) && ctx.Err() == nil; n++ {
				t := c.trip(ctx, rng, run, w, n, setup.Wallets[w], setup.Drivers[w], &earned)
				write(t)
				cmu.Lock()
				trips++
				if t.Authorize.Result != "ok" || t.Settle.Result != "ok" {
					failed++
				}
				cmu.Unlock()
			}
		})
	}
	tick := time.NewTicker(10 * time.Second)
	defer tick.Stop()
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	for {
		select {
		case <-done:
			fmt.Printf("workload done: %d trips, %d not completed\n", trips, failed)
			return nil
		case <-tick.C:
			cmu.Lock()
			fmt.Printf("%s trips=%d not-completed=%d\n", time.Now().Format("15:04:05"), trips, failed)
			cmu.Unlock()
		}
	}
}

type client struct {
	fare   farev1.FareServiceClient
	pay    farev1.PaymentsServiceClient
	budget time.Duration
}

func (c *client) trip(ctx context.Context, rng *rand.Rand, run string, w, n int, wallet, driver string, earned *int64) Trip {
	t := Trip{Type: "trip", Key: fmt.Sprintf("chaos-%s-%d-%d", run, w, n), Worker: w,
		Wallet: wallet, Driver: driver, Start: time.Now().UnixMilli()}
	defer func() { t.End = time.Now().UnixMilli() }()
	rider := fmt.Sprintf("chaos-%s-rider-%d", run, w)

	var q *farev1.Quote
	t.Quote = c.do(ctx, func(ctx context.Context) (err error) {
		q, err = c.fare.QuoteFare(ctx, &farev1.QuoteFareRequest{Region: region,
			DistanceMeters: 1000 + rng.Int64N(20000), DurationSeconds: 300 + rng.Int64N(1800), RiderId: rider})
		return err
	})
	if t.Quote.Result != "ok" {
		return t // no quote, no money moved: nothing to check
	}
	t.QuoteID = q.Id

	// Same key and same body on every attempt, so a retry after a lost
	// response replays the charge instead of creating a second one.
	var ch *farev1.Charge
	t.Authorize = c.do(ctx, func(ctx context.Context) (err error) {
		ch, err = c.pay.Authorize(ctx, &farev1.AuthorizeRequest{IdempotencyKey: t.Key,
			QuoteId: q.Id, RiderId: rider, WalletAccountId: wallet})
		return err
	})
	if t.Authorize.Result != "ok" {
		return t
	}
	t.ChargeID, t.Amount = ch.Id, ch.AuthorizedAmount

	if rng.IntN(10) == 0 {
		t.Action = "void"
		t.Settle = c.do(ctx, func(ctx context.Context) error {
			_, err := c.pay.Void(ctx, &farev1.VoidRequest{ChargeId: ch.Id})
			return err
		})
		return t
	}
	t.Action = "capture"
	var cap *farev1.Charge
	t.Settle = c.do(ctx, func(ctx context.Context) (err error) {
		cap, err = c.pay.Capture(ctx, &farev1.CaptureRequest{ChargeId: ch.Id, DriverAccountId: driver})
		return err
	})
	if t.Settle.Result != "ok" {
		return t
	}
	t.CapturedAmt = cap.CapturedAmount
	*earned += cap.CapturedFare - (cap.CapturedFare*2500+5000)/10000 - 1 // a cent under, never over

	if rng.IntN(7) == 0 {
		t.RefundKey, t.RefundAmt = t.Key+"-refund", min(100, cap.CapturedAmount)
		t.Refund = c.do(ctx, func(ctx context.Context) error {
			_, err := c.pay.Refund(ctx, &farev1.RefundRequest{ChargeId: ch.Id,
				IdempotencyKey: t.RefundKey, Amount: t.RefundAmt})
			return err
		})
	}
	if n%5 == 4 && *earned >= 1000 {
		t.PayoutKey, t.PayoutAmt = t.Key+"-payout", 1000
		t.Payout = c.do(ctx, func(ctx context.Context) error {
			_, err := c.pay.Payout(ctx, &farev1.PayoutRequest{IdempotencyKey: t.PayoutKey,
				DriverAccountId: driver, Amount: t.PayoutAmt})
			return err
		})
		if t.Payout.Result != "rejected" {
			*earned -= t.PayoutAmt // ok, or unknown (it may have happened)
		}
	}
	return t
}

// do retries fn on transient (temporary) errors, with the same request,
// until it gets a clear answer or the time limit runs out.
func (c *client) do(ctx context.Context, fn func(context.Context) error) Outcome {
	start := time.Now()
	var o Outcome
	backoff := 50 * time.Millisecond
	var failingSince time.Time
	for {
		o.Attempts++
		actx, cancel := context.WithTimeout(ctx, 3*time.Second)
		err := fn(actx)
		cancel()
		if err == nil {
			if !failingSince.IsZero() {
				o.OutageMs = max(o.OutageMs, time.Since(failingSince).Milliseconds())
			}
			o.Result = "ok"
			return o
		}
		st, _ := status.FromError(err)
		o.Reason = reason(st)
		if !transient(st.Code()) {
			o.Result = "rejected"
			return o
		}
		if failingSince.IsZero() {
			failingSince = time.Now()
		}
		if ctx.Err() != nil || time.Since(start) > c.budget {
			o.OutageMs = max(o.OutageMs, time.Since(failingSince).Milliseconds())
			o.Result = "unknown"
			return o
		}
		time.Sleep(backoff + rand.N(backoff))
		backoff = min(backoff*2, time.Second)
	}
}

// transient says whether retrying the same request could give a different
// answer. Business errors (NotFound, FailedPrecondition, ...) are final.
func transient(c codes.Code) bool {
	switch c {
	case codes.Unavailable, codes.DeadlineExceeded, codes.Internal, codes.Unknown,
		codes.Aborted, codes.ResourceExhausted, codes.Canceled:
		return true
	}
	return false
}

func reason(st *status.Status) string {
	for _, d := range st.Details() {
		if ei, ok := d.(*errdetails.ErrorInfo); ok {
			return ei.Reason
		}
	}
	if st.Code() == codes.Unknown && errors.Is(st.Err(), context.DeadlineExceeded) {
		return codes.DeadlineExceeded.String()
	}
	return st.Code().String()
}
