package ledger

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

const (
	idA = "00000000-0000-0000-0000-00000000000a"
	idB = "00000000-0000-0000-0000-00000000000b"
)

func TestValidate(t *testing.T) {
	ok := TransferRequest{IdempotencyKey: "k", Kind: "topup", Currency: "USD",
		Legs: []Leg{{idA, 100}, {idB, -100}}}
	if err := ok.Validate(); err != nil {
		t.Fatalf("valid request rejected: %v", err)
	}

	cases := map[string]func(r *TransferRequest){
		"no key":         func(r *TransferRequest) { r.IdempotencyKey = "" },
		"long key":       func(r *TransferRequest) { r.IdempotencyKey = strings.Repeat("k", 256) },
		"no kind":        func(r *TransferRequest) { r.Kind = "" },
		"bad currency":   func(r *TransferRequest) { r.Currency = "usd" },
		"one leg":        func(r *TransferRequest) { r.Legs = r.Legs[:1] },
		"unbalanced":     func(r *TransferRequest) { r.Legs = []Leg{{idA, 100}, {idB, -99}} },
		"zero amount":    func(r *TransferRequest) { r.Legs = []Leg{{idA, 0}, {idB, 0}} },
		"huge amount":    func(r *TransferRequest) { r.Legs = []Leg{{idA, MaxAmount + 1}, {idB, -MaxAmount - 1}} },
		"bad uuid":       func(r *TransferRequest) { r.Legs[0].AccountID = "nope" },
		"duplicate acct": func(r *TransferRequest) { r.Legs = []Leg{{idA, 100}, {strings.ToUpper(idA), -100}} },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			r := ok
			r.Legs = append([]Leg(nil), ok.Legs...)
			mutate(&r)
			if err := r.Validate(); !errors.Is(err, ErrInvalidRequest) {
				t.Fatalf("got %v, want ErrInvalidRequest", err)
			}
		})
	}
}

func TestHashIgnoresLegOrderAndCase(t *testing.T) {
	a := TransferRequest{Kind: "k", Currency: "USD", Legs: []Leg{{idA, 5}, {idB, -5}}}
	b := TransferRequest{Kind: "k", Currency: "USD", Legs: []Leg{{strings.ToUpper(idB), -5}, {idA, 5}}}
	if !bytes.Equal(a.Hash(), b.Hash()) {
		t.Fatal("same transfer hashed differently")
	}
	c := TransferRequest{Kind: "k", Currency: "USD", Legs: []Leg{{idA, 6}, {idB, -6}}}
	if bytes.Equal(a.Hash(), c.Hash()) {
		t.Fatal("different amounts hashed the same")
	}
}
