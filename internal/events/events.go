// Package events turns ledger events into bytes (and back) using Protobuf in
// the Confluent wire format (magic byte, schema ID, message index, payload).
// The schema is registered in the schema registry under the topic's "-value"
// subject.
package events

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/twmb/franz-go/pkg/sr"
	"google.golang.org/protobuf/proto"

	ledgerv1 "fareledger/gen/ledger/v1"
	"fareledger/internal/ledger"
	protofiles "fareledger/proto"
)

// EntryPostedTopic is the logical topic name, as stored in the outbox.
const EntryPostedTopic = ledger.EntryPostedTopic

// Subject is the schema-registry subject for a topic's values (TopicNameStrategy).
func Subject(topic string) string { return topic + "-value" }

// Codec encodes and decodes EntryPosted for one registered schema.
type Codec struct {
	serde    sr.Serde
	SchemaID int
}

// Register makes sure the current schema is registered under subject, and
// returns a codec for it. If the schema is already registered, it does
// nothing and returns the existing ID. If the registry rejects it as
// incompatible, it returns an error.
func Register(ctx context.Context, cl *sr.Client, subject string) (*Codec, error) {
	ss, err := cl.CreateSchema(ctx, subject, sr.Schema{
		Schema: protofiles.LedgerEventsV1,
		Type:   sr.TypeProtobuf,
	})
	if err != nil {
		return nil, fmt.Errorf("register schema for %s: %w", subject, err)
	}
	c := &Codec{SchemaID: ss.ID}
	c.serde.Register(ss.ID, &ledgerv1.EntryPosted{},
		sr.EncodeFn(func(v any) ([]byte, error) { return proto.Marshal(v.(*ledgerv1.EntryPosted)) }),
		sr.DecodeFn(func(b []byte, v any) error { return proto.Unmarshal(b, v.(*ledgerv1.EntryPosted)) }),
		sr.Index(0), // EntryPosted is the first message in the file
	)
	return c, nil
}

func (c *Codec) Encode(ev *ledgerv1.EntryPosted) ([]byte, error) { return c.serde.Encode(ev) }

func (c *Codec) Decode(b []byte) (*ledgerv1.EntryPosted, error) {
	ev := new(ledgerv1.EntryPosted)
	if err := c.serde.Decode(b, ev); err != nil {
		return nil, err
	}
	return ev, nil
}

// outboxEntryPosted is the JSON shape ledger.Post writes into outbox.payload.
type outboxEntryPosted struct {
	EntryID        int64     `json:"entry_id"`
	TransactionID  string    `json:"transaction_id"`
	IdempotencyKey string    `json:"idempotency_key"`
	Kind           string    `json:"kind"`
	AccountID      string    `json:"account_id"`
	Amount         int64     `json:"amount"`
	Currency       string    `json:"currency"`
	PostedAt       time.Time `json:"posted_at"`
}

// EntryPostedFromOutbox converts an outbox payload into the wire event.
func EntryPostedFromOutbox(payload []byte) (*ledgerv1.EntryPosted, error) {
	var p outboxEntryPosted
	if err := json.Unmarshal(payload, &p); err != nil {
		return nil, fmt.Errorf("decode outbox payload: %w", err)
	}
	if p.EntryID == 0 || p.AccountID == "" {
		return nil, fmt.Errorf("outbox payload missing entry_id or account_id: %s", payload)
	}
	return &ledgerv1.EntryPosted{
		EntryId:            p.EntryID,
		TransactionId:      p.TransactionID,
		IdempotencyKey:     p.IdempotencyKey,
		Kind:               p.Kind,
		AccountId:          p.AccountID,
		Amount:             p.Amount,
		Currency:           p.Currency,
		PostedAtUnixMicros: p.PostedAt.UnixMicro(),
	}, nil
}
