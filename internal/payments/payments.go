// Package payments runs the life of a charge on top of the ledger. A charge
// moves through a state machine: authorized, then captured or voided.
// Authorize puts the money on hold, capture takes it, void gives it back:
//
//	Authorize: wallet ──A──▶ hold                      (state authorized)
//	Capture:   hold ──A──▶ wallet (A - paid)            (state captured)
//	                       driver_payable (fare - commission)
//	                       platform_revenue (commission)
//	           promo_expense ──discount──▶ (funds the promo)
//	Void:      hold ──A──▶ wallet                       (state voided)
//	Refund:    platform_revenue ──amount──▶ wallet      (captured, any number, up to paid)
//	Payout:    driver_payable ──amount──▶ processor_clearing
//
// Each step (transition) is one Postgres transaction: lock the charge row,
// check that the step is allowed, post the ledger transfer (ledger.PostTx)
// and update the charge. Either all of it is saved or none of it is, so a
// charge's state and the money always agree. The row lock also makes steps
// on the same charge run one at a time (capture vs void, many refunds at
// once).
//
// Idempotency (a repeated request does not do the work twice): Authorize and
// Refund take an idempotency key from the client. Capture and Void use the
// charge state instead: repeating the same capture just returns the captured
// charge. Ledger keys are built from charge IDs, so even if a bug ran a step
// again, it could not post the money twice.
package payments

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"hash/fnv"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"fareledger/internal/ledger"
	"fareledger/internal/pricing"
)

var (
	ErrChargeNotFound              = errors.New("charge not found")
	ErrInvalidState                = errors.New("charge is not in a state that allows this")
	ErrQuoteUsed                   = errors.New("quote already has a charge")
	ErrPromoRedeemed               = errors.New("rider already redeemed this promo")
	ErrCaptureExceedsAuthorization = errors.New("rider's share exceeds the authorized amount")
	ErrRefundExceedsCapture        = errors.New("refund exceeds the captured amount not yet refunded")
)

type State string

const (
	StateAuthorized State = "authorized"
	StateCaptured   State = "captured"
	StateVoided     State = "voided"
)

type Charge struct {
	ID              string
	State           State
	RiderID         string
	WalletAccountID string
	HoldAccountID   string
	QuoteID         string
	Currency        string
	Region          string
	RuleVersion     int32
	CommissionBps   int32
	Fare            int64
	Discount        int64
	PromoCode       string
	Authorized      int64
	DriverAccountID string
	CapturedFare    int64
	CapturedAmount  int64
	Refunded        int64
	CreatedAt       time.Time
	Replayed        bool
}

type Service struct {
	pool   *pgxpool.Pool
	ledger *ledger.Ledger
	quotes *pricing.Quoter

	mu       sync.Mutex
	sysAccts map[string]string // "kind:currency" -> account ID
}

func New(pool *pgxpool.Pool, l *ledger.Ledger, quotes *pricing.Quoter) *Service {
	return &Service{pool: pool, ledger: l, quotes: quotes, sysAccts: map[string]string{}}
}

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ledger.ErrInvalidRequest, fmt.Sprintf(format, args...))
}

// ------------------------------------------------------------- authorize

type AuthorizeRequest struct {
	IdempotencyKey  string
	QuoteID         string
	RiderID         string
	WalletAccountID string
}

func (r AuthorizeRequest) hash() []byte {
	h := sha256.Sum256([]byte(r.QuoteID + "\x00" + r.RiderID + "\x00" + r.WalletAccountID))
	return h[:]
}

func (s *Service) Authorize(ctx context.Context, req AuthorizeRequest) (*Charge, error) {
	switch {
	case req.IdempotencyKey == "" || len(req.IdempotencyKey) > 255:
		return nil, invalid("idempotency_key is required (max 255 bytes)")
	case req.QuoteID == "" || req.RiderID == "":
		return nil, invalid("quote_id and rider_id are required")
	case !ledger.ValidAccountID(req.WalletAccountID):
		return nil, invalid("wallet_account_id is not a UUID")
	}
	hash := req.hash()
	if c, err := s.replayAuthorize(ctx, req.IdempotencyKey, hash); c != nil || err != nil {
		return c, err
	}

	q, err := s.quotes.Get(ctx, req.QuoteID)
	if err != nil {
		return nil, err
	}
	if q.RiderID != req.RiderID {
		return nil, invalid("quote was issued to a different rider")
	}
	wallet, err := s.ledger.GetAccount(ctx, req.WalletAccountID)
	if err != nil {
		return nil, err
	}
	if wallet.Kind != ledger.KindRiderWallet || wallet.Currency != q.Currency {
		return nil, invalid("wallet must be a %s rider_wallet", q.Currency)
	}
	hold, err := s.holdAccount(ctx, wallet)
	if err != nil {
		return nil, err
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	var promo *string
	if q.PromoCode != "" {
		promo = &q.PromoCode
	}
	var id string
	err = tx.QueryRow(ctx, `
		INSERT INTO charges (idempotency_key, request_hash, quote_id, rider_id,
			wallet_account_id, hold_account_id, currency, region, rule_version,
			commission_bps, fare, discount, promo_code, authorized_amount, state)
		VALUES ($1, $2, $3, $4, $5::text::uuid, $6::text::uuid, $7, $8, $9, $10, $11, $12, $13, $14, 'authorized')
		ON CONFLICT (idempotency_key) DO NOTHING
		RETURNING id::text`,
		req.IdempotencyKey, hash, q.ID, q.RiderID, wallet.ID, hold, q.Currency, q.Region,
		q.RuleVersion, q.CommissionBps, q.Price.Fare, q.Price.Discount, promo, q.Price.Total,
	).Scan(&id)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		// Another request with the same key was saved at the same time.
		_ = tx.Rollback(ctx)
		return s.replayAuthorize(ctx, req.IdempotencyKey, hash)
	case isUnique(err, "charges_quote_id_key"):
		// Either another key already used this quote, or another request
		// with our own key got there first, and the quote index caught it
		// before the key index did.
		_ = tx.Rollback(ctx)
		if c, rerr := s.replayAuthorize(ctx, req.IdempotencyKey, hash); c != nil || rerr != nil {
			return c, rerr
		}
		return nil, ErrQuoteUsed
	case err != nil:
		return nil, err
	}

	if promo != nil {
		_, err := tx.Exec(ctx, `INSERT INTO promo_redemptions (promo_code, rider_id, charge_id)
			VALUES ($1, $2, $3::text::uuid)`, *promo, q.RiderID, id)
		if isUnique(err, "promo_redemptions_pkey") {
			return nil, ErrPromoRedeemed
		}
		if err != nil {
			return nil, err
		}
	}

	if _, err := s.ledger.PostTx(ctx, tx, ledger.TransferRequest{
		IdempotencyKey: "charge:" + id + ":authorize",
		Kind:           "charge_authorize",
		Currency:       q.Currency,
		Legs: []ledger.Leg{
			{AccountID: wallet.ID, Amount: -q.Price.Total},
			{AccountID: hold, Amount: q.Price.Total},
		},
	}); err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return s.Get(ctx, id)
}

// replayAuthorize returns (nil, nil) if no charge has this key.
func (s *Service) replayAuthorize(ctx context.Context, key string, hash []byte) (*Charge, error) {
	var id string
	var stored []byte
	err := s.pool.QueryRow(ctx, `SELECT id::text, request_hash FROM charges WHERE idempotency_key = $1`,
		key).Scan(&id, &stored)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if string(stored) != string(hash) {
		return nil, ledger.ErrIdempotencyConflict
	}
	c, err := s.Get(ctx, id)
	if c != nil {
		c.Replayed = true
	}
	return c, err
}

// ------------------------------------------------------------- capture / void

func (s *Service) Capture(ctx context.Context, chargeID, driverAccountID string, finalFare int64) (*Charge, error) {
	if !ledger.ValidAccountID(driverAccountID) {
		return nil, invalid("driver_account_id is not a UUID")
	}
	if finalFare < 0 {
		return nil, invalid("final_fare must not be negative")
	}
	// Look up the accounts before we take a connection for the transaction.
	// If we used the pool from inside the transaction, under heavy load all
	// connections could be taken by transactions that each wait for a
	// second connection, and nothing could move.
	pre, err := s.Get(ctx, chargeID)
	if err != nil {
		return nil, err
	}
	driver, err := s.ledger.GetAccount(ctx, driverAccountID)
	if err != nil {
		return nil, err
	}
	if driver.Kind != ledger.KindDriverPayable || driver.Currency != pre.Currency {
		return nil, invalid("driver account must be a %s driver_payable", pre.Currency)
	}
	revenue, err := s.systemAccount(ctx, ledger.KindPlatformRevenue, pre.Currency, chargeID)
	if err != nil {
		return nil, err
	}
	promoExpense, err := s.systemAccount(ctx, ledger.KindPromoExpense, pre.Currency, chargeID)
	if err != nil {
		return nil, err
	}
	return s.transition(ctx, chargeID, func(tx pgx.Tx, c *Charge) (bool, error) {
		fare := finalFare
		if fare == 0 {
			fare = c.Fare
		}
		switch c.State {
		case StateCaptured:
			if c.DriverAccountID == normalise(driverAccountID) && c.CapturedFare == fare {
				return true, nil // identical retry
			}
			return false, fmt.Errorf("%w: already captured with different parameters", ErrInvalidState)
		case StateVoided:
			return false, fmt.Errorf("%w: charge is voided", ErrInvalidState)
		}

		discount := min(c.Discount, fare-1) // the rider always pays something
		paid := fare - discount
		if paid > c.Authorized {
			return false, fmt.Errorf("%w: rider owes %d, authorized %d", ErrCaptureExceedsAuthorization, paid, c.Authorized)
		}
		commission := pricing.Commission(fare, c.CommissionBps)

		legs := nonZero(
			ledger.Leg{AccountID: c.HoldAccountID, Amount: -c.Authorized},
			ledger.Leg{AccountID: c.WalletAccountID, Amount: c.Authorized - paid},
			ledger.Leg{AccountID: driver.ID, Amount: fare - commission},
			ledger.Leg{AccountID: revenue, Amount: commission},
			ledger.Leg{AccountID: promoExpense, Amount: -discount},
		)
		if _, err := s.ledger.PostTx(ctx, tx, ledger.TransferRequest{
			IdempotencyKey: "charge:" + c.ID + ":capture",
			Kind:           "charge_capture",
			Currency:       c.Currency,
			Legs:           legs,
		}); err != nil {
			return false, err
		}
		_, err = tx.Exec(ctx, `UPDATE charges SET state = 'captured', driver_account_id = $2::text::uuid,
			captured_fare = $3, captured_amount = $4, updated_at = now()
			WHERE id = $1::text::uuid`, c.ID, driver.ID, fare, paid)
		return false, err
	})
}

func (s *Service) Void(ctx context.Context, chargeID string) (*Charge, error) {
	return s.transition(ctx, chargeID, func(tx pgx.Tx, c *Charge) (bool, error) {
		switch c.State {
		case StateVoided:
			return true, nil
		case StateCaptured:
			return false, fmt.Errorf("%w: charge is captured; refund it instead", ErrInvalidState)
		}
		if _, err := s.ledger.PostTx(ctx, tx, ledger.TransferRequest{
			IdempotencyKey: "charge:" + c.ID + ":void",
			Kind:           "charge_void",
			Currency:       c.Currency,
			Legs: []ledger.Leg{
				{AccountID: c.HoldAccountID, Amount: -c.Authorized},
				{AccountID: c.WalletAccountID, Amount: c.Authorized},
			},
		}); err != nil {
			return false, err
		}
		// The trip never happened, so the rider keeps their promo.
		if _, err := tx.Exec(ctx, `DELETE FROM promo_redemptions WHERE charge_id = $1::text::uuid`, c.ID); err != nil {
			return false, err
		}
		_, err := tx.Exec(ctx, `UPDATE charges SET state = 'voided', updated_at = now()
			WHERE id = $1::text::uuid`, c.ID)
		return false, err
	})
}

// transition locks the charge and runs fn. fn must only use tx, never the
// pool (see Capture). fn returns replay=true when the charge is already in
// the end state that was asked for, so nothing should be written.
func (s *Service) transition(ctx context.Context, chargeID string, fn func(pgx.Tx, *Charge) (bool, error)) (*Charge, error) {
	if !ledger.ValidAccountID(chargeID) {
		return nil, ErrChargeNotFound
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	c, err := getCharge(ctx, tx, chargeID, true)
	if err != nil {
		return nil, err
	}
	replay, err := fn(tx, c)
	if err != nil {
		return nil, err
	}
	if replay {
		c.Replayed = true
		return c, nil
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return s.Get(ctx, chargeID)
}

// ------------------------------------------------------------- refunds

type Refund struct {
	ID          string
	ChargeID    string
	Amount      int64
	ChargeTotal int64 // charge's refunded total after this refund
	Replayed    bool
}

func (s *Service) Refund(ctx context.Context, chargeID, key string, amount int64) (*Refund, error) {
	if key == "" || len(key) > 255 {
		return nil, invalid("idempotency_key is required (max 255 bytes)")
	}
	if amount <= 0 {
		return nil, invalid("amount must be positive")
	}
	pre, err := s.Get(ctx, chargeID) // see Capture: resolve accounts first
	if err != nil {
		return nil, err
	}
	// Same shard as the capture, since the shard is chosen by charge ID.
	revenue, err := s.systemAccount(ctx, ledger.KindPlatformRevenue, pre.Currency, chargeID)
	if err != nil {
		return nil, err
	}
	var out *Refund
	_, err = s.transition(ctx, chargeID, func(tx pgx.Tx, c *Charge) (bool, error) {
		// The charge lock makes refunds of one charge run one at a time, so
		// this read sees any earlier refund with the same key.
		var prev Refund
		var prevCharge string
		err := tx.QueryRow(ctx, `SELECT id::text, charge_id::text, amount FROM refunds
			WHERE idempotency_key = $1`, key).Scan(&prev.ID, &prevCharge, &prev.Amount)
		switch {
		case err == nil:
			if prevCharge != c.ID || prev.Amount != amount {
				return false, ledger.ErrIdempotencyConflict
			}
			out = &Refund{ID: prev.ID, ChargeID: c.ID, Amount: amount, ChargeTotal: c.Refunded, Replayed: true}
			return true, nil
		case !errors.Is(err, pgx.ErrNoRows):
			return false, err
		}

		if c.State != StateCaptured {
			return false, fmt.Errorf("%w: only captured charges can be refunded", ErrInvalidState)
		}
		if amount > c.CapturedAmount-c.Refunded {
			return false, fmt.Errorf("%w: %d requested, %d refundable", ErrRefundExceedsCapture,
				amount, c.CapturedAmount-c.Refunded)
		}
		ltx, err := s.ledger.PostTx(ctx, tx, ledger.TransferRequest{
			IdempotencyKey: "refund:" + key,
			Kind:           "charge_refund",
			Currency:       c.Currency,
			Legs: []ledger.Leg{
				{AccountID: revenue, Amount: -amount},
				{AccountID: c.WalletAccountID, Amount: amount},
			},
		})
		if err != nil {
			return false, err
		}
		out = &Refund{ChargeID: c.ID, Amount: amount, ChargeTotal: c.Refunded + amount}
		if err := tx.QueryRow(ctx, `INSERT INTO refunds (charge_id, idempotency_key, amount, ledger_transaction_id)
			VALUES ($1::text::uuid, $2, $3, $4::text::uuid) RETURNING id::text`,
			c.ID, key, amount, ltx.ID).Scan(&out.ID); err != nil {
			return false, err
		}
		_, err = tx.Exec(ctx, `UPDATE charges SET refunded_amount = refunded_amount + $2, updated_at = now()
			WHERE id = $1::text::uuid`, c.ID, amount)
		return false, err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ------------------------------------------------------------- payouts

// Payout moves a driver's earnings out to the processor. The ledger refuses
// to take a driver_payable account below zero, so drivers can't be overpaid.
func (s *Service) Payout(ctx context.Context, key, driverAccountID string, amount int64) (*ledger.Transaction, error) {
	if key == "" || len(key) > 255 {
		return nil, invalid("idempotency_key is required (max 255 bytes)")
	}
	if amount <= 0 {
		return nil, invalid("amount must be positive")
	}
	driver, err := s.ledger.GetAccount(ctx, driverAccountID)
	if err != nil {
		return nil, err
	}
	if driver.Kind != ledger.KindDriverPayable {
		return nil, invalid("payouts are only from driver_payable accounts")
	}
	clearing, err := s.systemAccount(ctx, ledger.KindProcessorClearing, driver.Currency, key)
	if err != nil {
		return nil, err
	}
	return s.ledger.Post(ctx, ledger.TransferRequest{
		IdempotencyKey: "payout:" + key,
		Kind:           "payout",
		Currency:       driver.Currency,
		Legs: []ledger.Leg{
			{AccountID: driver.ID, Amount: -amount},
			{AccountID: clearing, Amount: amount},
		},
	})
}

// ------------------------------------------------------------- reads

const chargeColumns = `id::text, state, rider_id, wallet_account_id::text, hold_account_id::text,
	quote_id, currency, region, rule_version, commission_bps, fare, discount,
	coalesce(promo_code, ''), authorized_amount, coalesce(driver_account_id::text, ''),
	coalesce(captured_fare, 0), coalesce(captured_amount, 0), refunded_amount, created_at`

type querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func getCharge(ctx context.Context, q querier, id string, lock bool) (*Charge, error) {
	if !ledger.ValidAccountID(id) {
		return nil, ErrChargeNotFound
	}
	sql := `SELECT ` + chargeColumns + ` FROM charges WHERE id = $1::text::uuid`
	if lock {
		sql += ` FOR UPDATE`
	}
	var c Charge
	err := q.QueryRow(ctx, sql, id).Scan(&c.ID, &c.State, &c.RiderID, &c.WalletAccountID,
		&c.HoldAccountID, &c.QuoteID, &c.Currency, &c.Region, &c.RuleVersion, &c.CommissionBps,
		&c.Fare, &c.Discount, &c.PromoCode, &c.Authorized, &c.DriverAccountID, &c.CapturedFare,
		&c.CapturedAmount, &c.Refunded, &c.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrChargeNotFound
	}
	return &c, err
}

func (s *Service) Get(ctx context.Context, id string) (*Charge, error) {
	return getCharge(ctx, s.pool, id, false)
}

// ------------------------------------------------------------- accounts

// holdAccount returns the wallet's hold account, creating it on first use.
func (s *Service) holdAccount(ctx context.Context, wallet ledger.Account) (string, error) {
	return getOrCreate(ctx, s.pool,
		`SELECT hold_account_id::text FROM wallet_holds WHERE wallet_account_id = $1::text::uuid`,
		`INSERT INTO wallet_holds (wallet_account_id, hold_account_id) VALUES ($1::text::uuid, $2::text::uuid)
		 ON CONFLICT DO NOTHING`,
		wallet.ID, ledger.KindRiderHold, wallet.Currency, false)
}

// SystemAccountShards is how many sub-accounts (shards) each platform account
// is split into. The ledger locks every account a transfer touches until
// commit. With only one platform_revenue account, every capture wrote to it,
// so all captures had to run one at a time: load tests topped out at ~170
// trips/s, with 18-20 sessions waiting on that one row (docs/benchmarks.md).
// Each charge uses one shard, picked by hashing its ID. So captures wait on
// each other only 1/16th as often, and a charge's refunds use the same shard
// as its capture.
const SystemAccountShards = 16

// ShardFor picks the shard for a key (a charge ID, or a payout key).
func ShardFor(key string) int {
	h := fnv.New32a()
	h.Write([]byte(key))
	return int(h.Sum32() % SystemAccountShards)
}

// systemAccount returns the platform account of a kind and currency for
// shardKey's shard, e.g. platform_revenue:USD:07, creating it on first use.
// Platform accounts may go negative (promo spend, refunds beyond revenue,
// money owed by the processor).
func (s *Service) systemAccount(ctx context.Context, kind, currency, shardKey string) (string, error) {
	name := fmt.Sprintf("%s:%s:%02d", kind, currency, ShardFor(shardKey))
	s.mu.Lock()
	id, ok := s.sysAccts[name]
	s.mu.Unlock()
	if ok {
		return id, nil
	}
	id, err := getOrCreate(ctx, s.pool,
		`SELECT account_id::text FROM system_accounts WHERE name = $1`,
		`INSERT INTO system_accounts (name, account_id) VALUES ($1, $2::text::uuid) ON CONFLICT DO NOTHING`,
		name, kind, currency, true)
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	s.sysAccts[name] = id
	s.mu.Unlock()
	return id, nil
}

// PlatformBalance is the total balance of a platform account across all its
// shards (and the unsharded account used before sharding, if any).
func (s *Service) PlatformBalance(ctx context.Context, kind, currency string) (int64, error) {
	rows, err := s.pool.Query(ctx, `SELECT account_id::text FROM system_accounts
		WHERE name = $1 OR starts_with(name, $1 || ':')`, kind+":"+currency)
	if err != nil {
		return 0, err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, err
	}
	var total int64
	for _, id := range ids {
		b, err := s.ledger.Balance(ctx, id)
		if err != nil {
			return 0, err
		}
		total += b
	}
	return total, nil
}

// getOrCreate looks up an account by key. If it is missing, it creates an
// account and links it under key in one transaction. If another caller links
// one first, our transaction rolls back (with the account we created), and
// we read theirs instead.
func getOrCreate(ctx context.Context, pool *pgxpool.Pool, selectSQL, linkSQL, key, kind, currency string, allowNegative bool) (string, error) {
	for range 2 {
		var id string
		err := pool.QueryRow(ctx, selectSQL, key).Scan(&id)
		if err == nil {
			return id, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return "", err
		}
		err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			var acct string
			if err := tx.QueryRow(ctx, `INSERT INTO accounts (kind, currency, allow_negative)
				VALUES ($1, $2, $3) RETURNING id::text`, kind, currency, allowNegative).Scan(&acct); err != nil {
				return err
			}
			tag, err := tx.Exec(ctx, linkSQL, key, acct)
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 0 {
				return errLostRace
			}
			return nil
		})
		if err != nil && !errors.Is(err, errLostRace) {
			return "", err
		}
	}
	var id string
	err := pool.QueryRow(ctx, selectSQL, key).Scan(&id)
	return id, err
}

var errLostRace = errors.New("lost creation race")

// ------------------------------------------------------------- helpers

func nonZero(legs ...ledger.Leg) []ledger.Leg {
	out := legs[:0]
	for _, l := range legs {
		if l.Amount != 0 {
			out = append(out, l)
		}
	}
	return out
}

func normalise(id string) string {
	b := []byte(id)
	for i, c := range b {
		if c >= 'A' && c <= 'F' {
			b[i] = c + ('a' - 'A')
		}
	}
	return string(b)
}

func isUnique(err error, constraint string) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == constraint
}
