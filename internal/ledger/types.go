package ledger

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"time"
)

var (
	ErrInvalidRequest      = errors.New("invalid request")
	ErrAccountNotFound     = errors.New("account not found")
	ErrCurrencyMismatch    = errors.New("currency mismatch")
	ErrInsufficientFunds   = errors.New("insufficient funds")
	ErrIdempotencyConflict = errors.New("idempotency key reused with a different request")
)

// Account kinds. Only processor_clearing (money owed to/from the outside
// world) is normally allowed to go negative.
const (
	KindRiderWallet       = "rider_wallet"
	KindDriverPayable     = "driver_payable"
	KindPlatformRevenue   = "platform_revenue"
	KindPromoExpense      = "promo_expense"
	KindProcessorClearing = "processor_clearing"
	// KindRiderHold holds authorized-but-not-captured money, one per wallet.
	KindRiderHold = "rider_hold"
)

const (
	// MaxLegs and MaxAmount together guarantee the leg sum cannot overflow int64.
	MaxLegs      = 64
	MaxAmount    = int64(1) << 53
	maxKeyLength = 255
)

var (
	currencyRE = regexp.MustCompile(`^[A-Z]{3}$`)
	uuidRE     = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
)

type Account struct {
	ID            string    `json:"id"`
	Kind          string    `json:"kind"`
	Currency      string    `json:"currency"`
	AllowNegative bool      `json:"allow_negative"`
	CreatedAt     time.Time `json:"created_at"`
}

// Leg is one side of a transfer: a signed amount in minor units.
// Positive increases the account's balance, negative decreases it.
type Leg struct {
	AccountID string `json:"account_id"`
	Amount    int64  `json:"amount"`
}

type TransferRequest struct {
	IdempotencyKey string `json:"-"`
	Kind           string `json:"kind"`
	Currency       string `json:"currency"`
	Legs           []Leg  `json:"legs"`
}

type Transaction struct {
	ID             string    `json:"id"`
	IdempotencyKey string    `json:"idempotency_key"`
	Kind           string    `json:"kind"`
	Currency       string    `json:"currency"`
	Legs           []Leg     `json:"legs"`
	CreatedAt      time.Time `json:"created_at"`
	// Replayed is true when this call matched an earlier request with the
	// same idempotency key and nothing new was written.
	Replayed bool `json:"-"`
}

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidRequest, fmt.Sprintf(format, args...))
}

func ValidAccountID(id string) bool { return uuidRE.MatchString(id) }

// Validate checks everything that can be checked without the database.
func (r TransferRequest) Validate() error {
	switch {
	case r.IdempotencyKey == "":
		return invalid("idempotency key is required")
	case len(r.IdempotencyKey) > maxKeyLength:
		return invalid("idempotency key longer than %d bytes", maxKeyLength)
	case r.Kind == "":
		return invalid("kind is required")
	case !currencyRE.MatchString(r.Currency):
		return invalid("currency must be a 3-letter upper-case ISO code")
	case len(r.Legs) < 2:
		return invalid("a transfer needs at least two legs")
	case len(r.Legs) > MaxLegs:
		return invalid("a transfer has at most %d legs", MaxLegs)
	}
	seen := make(map[string]bool, len(r.Legs))
	var sum int64
	for i, l := range r.Legs {
		if !ValidAccountID(l.AccountID) {
			return invalid("leg %d: account_id is not a UUID", i)
		}
		id := normaliseUUID(l.AccountID)
		if seen[id] {
			return invalid("leg %d: account appears twice", i)
		}
		seen[id] = true
		if l.Amount == 0 || l.Amount > MaxAmount || l.Amount < -MaxAmount {
			return invalid("leg %d: amount must be non-zero and within ±2^53", i)
		}
		sum += l.Amount
	}
	if sum != 0 {
		return invalid("legs sum to %d, not 0", sum)
	}
	return nil
}

// sortedLegs returns a copy with lower-case account IDs, ordered by ID. Leg
// order carries no meaning, so it is normalised for hashing and lock ordering
// (lower-case hex sorts the same as Postgres orders uuid values).
func (r TransferRequest) sortedLegs() []Leg {
	legs := make([]Leg, len(r.Legs))
	for i, l := range r.Legs {
		legs[i] = Leg{AccountID: normaliseUUID(l.AccountID), Amount: l.Amount}
	}
	sort.Slice(legs, func(i, j int) bool { return legs[i].AccountID < legs[j].AccountID })
	return legs
}

// Hash fingerprints the request body so a reused key with a different body
// is detected instead of silently replaying the old result.
func (r TransferRequest) Hash() []byte {
	h := sha256.New()
	writeField := func(s string) {
		var n [8]byte
		binary.BigEndian.PutUint64(n[:], uint64(len(s)))
		h.Write(n[:])
		h.Write([]byte(s))
	}
	writeField(r.Kind)
	writeField(r.Currency)
	for _, l := range r.sortedLegs() {
		writeField(l.AccountID)
		var a [8]byte
		binary.BigEndian.PutUint64(a[:], uint64(l.Amount))
		h.Write(a[:])
	}
	return h.Sum(nil)
}

func normaliseUUID(id string) string {
	b := []byte(id)
	for i, c := range b {
		if c >= 'A' && c <= 'F' {
			b[i] = c + ('a' - 'A')
		}
	}
	return string(b)
}
