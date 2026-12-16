package events

import (
	"testing"
	"time"
)

func TestEntryPostedFromOutbox(t *testing.T) {
	// The shape ledger.Post writes via jsonb_build_object.
	payload := []byte(`{"entry_id": 42, "transaction_id": "t-1", "idempotency_key": "k-1",
		"kind": "fare", "account_id": "a-1", "amount": -700, "currency": "USD",
		"posted_at": "2026-12-16T03:33:46.870911+00:00"}`)
	ev, err := EntryPostedFromOutbox(payload)
	if err != nil {
		t.Fatal(err)
	}
	want := time.Date(2026, 12, 16, 3, 33, 46, 870911000, time.UTC).UnixMicro()
	if ev.GetEntryId() != 42 || ev.GetAmount() != -700 || ev.GetAccountId() != "a-1" ||
		ev.GetPostedAtUnixMicros() != want || ev.GetKind() != "fare" || ev.GetIdempotencyKey() != "k-1" {
		t.Fatalf("got %+v", ev)
	}
	if _, err := EntryPostedFromOutbox([]byte(`{"amount": 1}`)); err == nil {
		t.Fatal("accepted a payload without entry_id")
	}
}
