package grpcapi_test

// End-to-end tests through the real servers: REST via grpc-gateway, and gRPC.
// They need DATABASE_URL and REDIS_ADDR, and are skipped if those are not set.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	farev1 "fareledger/gen/fare/v1"
	"fareledger/internal/db"
	"fareledger/internal/grpcapi"
	"fareledger/internal/ledger"
	"fareledger/internal/payments"
	"fareledger/internal/pricing"
)

type stack struct {
	t      *testing.T
	ledger *ledger.Ledger
	rest   string
	client farev1.PaymentsServiceClient
}

func start(t *testing.T) *stack {
	t.Helper()
	dsn, raddr := os.Getenv("DATABASE_URL"), os.Getenv("REDIS_ADDR")
	if dsn == "" || raddr == "" {
		t.Skip("DATABASE_URL and REDIS_ADDR are required")
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	// Cleanups run in reverse order (last added runs first). cancel must run
	// first so cache.Run gives back its LISTEN connection; if not, pool.Close
	// waits for it forever.
	t.Cleanup(func() { cancel(); pool.Close() })
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	rdb := redis.NewClient(&redis.Options{Addr: raddr})
	t.Cleanup(func() { _ = rdb.Close() })

	cache, err := pricing.NewCache(ctx, pool, log)
	if err != nil {
		t.Fatal(err)
	}
	go cache.Run(ctx)
	quoter := pricing.NewQuoter(cache, rdb, log)
	quoter.KeyPrefix = fmt.Sprintf("api%d:", rand.IntN(1e9))
	l := ledger.New(pool)
	api := grpcapi.New(quoter, cache, payments.New(pool, l, quoter),
		func(ctx context.Context, r pricing.Rule) (pricing.Rule, error) {
			out, err := pricing.PublishRule(ctx, pool, r)
			if err == nil {
				err = cache.Reload(ctx) // don't race the NOTIFY in a test
			}
			return out, err
		})

	gs := grpc.NewServer(grpc.UnaryInterceptor(grpcapi.Interceptor(log)))
	api.Register(gs)
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = gs.Serve(lis) }()
	t.Cleanup(gs.Stop)

	gw, err := grpcapi.Gateway(ctx, lis.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	hs := httptest.NewServer(gw)
	t.Cleanup(hs.Close)

	conn, err := grpc.NewClient(lis.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return &stack{t: t, ledger: l, rest: hs.URL, client: farev1.NewPaymentsServiceClient(conn)}
}

// call does a REST request and decodes the JSON response into a map.
func (s *stack) call(method, path string, body any) (int, map[string]any) {
	s.t.Helper()
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, s.rest+path, r)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		s.t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func (s *stack) account(kind string, funds int64) string {
	s.t.Helper()
	ctx := context.Background()
	a, err := s.ledger.CreateAccount(ctx, kind, "USD", false)
	if err != nil {
		s.t.Fatal(err)
	}
	if funds > 0 {
		c, _ := s.ledger.CreateAccount(ctx, ledger.KindProcessorClearing, "USD", true)
		if _, err := s.ledger.Post(ctx, ledger.TransferRequest{
			IdempotencyKey: fmt.Sprintf("api-fund-%d", rand.Int64()), Kind: "topup", Currency: "USD",
			Legs: []ledger.Leg{{AccountID: a.ID, Amount: funds}, {AccountID: c.ID, Amount: -funds}},
		}); err != nil {
			s.t.Fatal(err)
		}
	}
	return a.ID
}

// reason pulls google.rpc.ErrorInfo.reason out of a gateway error body.
func reason(body map[string]any) string {
	details, _ := body["details"].([]any)
	for _, d := range details {
		if m, ok := d.(map[string]any); ok {
			if r, ok := m["reason"].(string); ok {
				return r
			}
		}
	}
	return ""
}

func TestRESTAndGRPCEndToEnd(t *testing.T) {
	s := start(t)
	region := fmt.Sprintf("api-%d", rand.IntN(1e9))

	code, rule := s.call("POST", "/v1/pricing-rules", map[string]any{"rule": map[string]any{
		"region": region, "currency": "USD", "base_fare": 250, "per_km": 120, "per_minute": 30,
		"minimum_fare": 700, "booking_fee": 200, "max_surge_bps": 30000, "commission_bps": 2500,
	}})
	if code != 200 || rule["version"] != float64(1) {
		t.Fatalf("publish rule: %d %v", code, rule)
	}
	if code, got := s.call("GET", "/v1/pricing-rules/"+region, nil); code != 200 || got["base_fare"] != "250" {
		t.Fatalf("get rule: %d %v", code, got)
	}

	wallet := s.account(ledger.KindRiderWallet, 3000)
	driver := s.account(ledger.KindDriverPayable, 0)

	code, quote := s.call("POST", "/v1/quotes", map[string]any{
		"region": region, "distance_meters": 5250, "duration_seconds": 900, "rider_id": "r1"})
	// No surge set for this region: 1330 metered + 200 fee = 1530.
	if code != 200 || quote["fare"] != "1530" || quote["total"] != "1530" || quote["surge_bps"] != float64(10000) {
		t.Fatalf("quote: %d %v", code, quote)
	}

	auth := map[string]any{"idempotency_key": "k-" + region, "quote_id": quote["id"],
		"rider_id": "r1", "wallet_account_id": wallet}
	code, charge := s.call("POST", "/v1/charges", auth)
	if code != 200 || charge["state"] != "CHARGE_STATE_AUTHORIZED" || charge["replayed"] != false {
		t.Fatalf("authorize: %d %v", code, charge)
	}
	if code, again := s.call("POST", "/v1/charges", auth); code != 200 || again["replayed"] != true || again["id"] != charge["id"] {
		t.Fatalf("replay: %d %v", code, again)
	}

	_, quote2 := s.call("POST", "/v1/quotes", map[string]any{
		"region": region, "distance_meters": 100000, "duration_seconds": 3600, "rider_id": "r1"})
	auth["quote_id"] = quote2["id"]
	if code, body := s.call("POST", "/v1/charges", auth); code != 409 || reason(body) != "IDEMPOTENCY_KEY_REUSED" {
		t.Fatalf("key reuse: %d %v", code, body)
	}
	auth["idempotency_key"] = "k2-" + region
	if code, body := s.call("POST", "/v1/charges", auth); code != 400 || reason(body) != "INSUFFICIENT_FUNDS" {
		t.Fatalf("insufficient funds: %d %v", code, body)
	}

	// Capture over gRPC, then refund over REST.
	id := charge["id"].(string)
	captured, err := s.client.Capture(context.Background(), &farev1.CaptureRequest{ChargeId: id, DriverAccountId: driver})
	if err != nil || captured.GetState() != farev1.ChargeState_CHARGE_STATE_CAPTURED || captured.GetCapturedAmount() != 1530 {
		t.Fatalf("capture: %v %v", captured, err)
	}
	if _, err := s.client.Void(context.Background(), &farev1.VoidRequest{ChargeId: id}); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("void after capture: %v", err)
	}
	code, body := s.call("POST", "/v1/charges/"+id+"/refunds", map[string]any{"idempotency_key": "r-" + region, "amount": 2000})
	if code != 400 || reason(body) != "REFUND_EXCEEDS_CAPTURE" {
		t.Fatalf("over-refund: %d %v", code, body)
	}
	code, body = s.call("POST", "/v1/charges/"+id+"/refunds", map[string]any{"idempotency_key": "r-" + region, "amount": 530})
	if code != 200 || body["charge_refunded_total"] != "530" {
		t.Fatalf("refund: %d %v", code, body)
	}

	code, got := s.call("GET", "/v1/charges/"+id, nil)
	if code != 200 || got["refunded_amount"] != "530" || got["driver_account_id"] != driver {
		t.Fatalf("get charge: %d %v", code, got)
	}
	if code, body := s.call("GET", "/v1/charges/00000000-0000-0000-0000-000000000000", nil); code != 404 || reason(body) != "CHARGE_NOT_FOUND" {
		t.Fatalf("missing charge: %d %v", code, body)
	}

	// Driver earned 1530 - 383 commission = 1147; a payout of more is refused.
	code, body = s.call("POST", "/v1/payouts", map[string]any{"idempotency_key": "p-" + region, "driver_account_id": driver, "amount": 1148})
	if code != 400 || reason(body) != "INSUFFICIENT_FUNDS" {
		t.Fatalf("over-payout: %d %v", code, body)
	}
	code, body = s.call("POST", "/v1/payouts", map[string]any{"idempotency_key": "p2-" + region, "driver_account_id": driver, "amount": 1147})
	if code != 200 || body["ledger_transaction_id"] == "" || body["replayed"] != false {
		t.Fatalf("payout: %d %v", code, body)
	}
	if b, _ := s.ledger.Balance(context.Background(), driver); b != 0 {
		t.Fatalf("driver balance %d after payout", b)
	}
	if b, _ := s.ledger.Balance(context.Background(), wallet); b != 3000-1530+530 {
		t.Fatalf("wallet %d", b)
	}
}
