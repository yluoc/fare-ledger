package outbox_test

// Integration tests: they need DATABASE_URL, KAFKA_BROKERS and
// SCHEMA_REGISTRY_URL (see Makefile), or they are skipped. Each test publishes
// to its own topic prefix and only checks its own accounts. So old outbox
// rows from other tests or runs do no harm (they also get published to this
// test's topic).

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/sr"

	ledgerv1 "fareledger/gen/ledger/v1"
	"fareledger/internal/db"
	"fareledger/internal/events"
	"fareledger/internal/ledger"
	"fareledger/internal/outbox"
	"fareledger/internal/projector"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

type env struct {
	pool     *pgxpool.Pool
	ledger   *ledger.Ledger
	brokers  []string
	kafka    *kgo.Client
	registry *sr.Client
	prefix   string // topic prefix unique to this test
	topic    string // prefix + events.EntryPostedTopic
	codec    *events.Codec
}

func setup(t *testing.T) *env {
	t.Helper()
	dsn, brokers, srURL := os.Getenv("DATABASE_URL"), os.Getenv("KAFKA_BROKERS"), os.Getenv("SCHEMA_REGISTRY_URL")
	if dsn == "" || brokers == "" || srURL == "" {
		t.Skip("DATABASE_URL, KAFKA_BROKERS and SCHEMA_REGISTRY_URL are required")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}

	e := &env{pool: pool, ledger: ledger.New(pool), brokers: strings.Split(brokers, ",")}
	e.prefix = fmt.Sprintf("test-%d-%d-", time.Now().UnixNano(), rand.IntN(1e6))
	e.topic = e.prefix + events.EntryPostedTopic

	e.kafka, err = kgo.NewClient(kgo.SeedBrokers(e.brokers...))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.kafka.Close)
	adm := kadm.NewClient(e.kafka)
	if err := outbox.EnsureTopic(ctx, adm, e.topic, 6, 1); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = adm.DeleteTopics(context.Background(), e.topic) })

	e.registry, err = sr.NewClient(sr.URLs(srURL))
	if err != nil {
		t.Fatal(err)
	}
	e.codec, err = events.Register(ctx, e.registry, events.Subject(e.topic))
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func (e *env) relay(cfg outbox.Config) *outbox.Relay {
	cfg.TopicPrefix = e.prefix
	return outbox.New(e.pool, e.kafka, e.codec, cfg, quiet)
}

// workload creates a clearing account with money in it, plus wallets, and
// posts random transfers between them at the same time. It returns all
// account IDs.
func (e *env) workload(t *testing.T, wallets, transfers int) []string {
	t.Helper()
	ctx := context.Background()
	clearing, err := e.ledger.CreateAccount(ctx, ledger.KindProcessorClearing, "USD", true)
	if err != nil {
		t.Fatal(err)
	}
	ids := []string{clearing.ID}
	for range wallets {
		a, err := e.ledger.CreateAccount(ctx, ledger.KindRiderWallet, "USD", false)
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, a.ID)
	}
	var wg sync.WaitGroup
	var seq atomic.Int64
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range transfers / 8 {
				from := ids[rand.IntN(len(ids))]
				to := ids[rand.IntN(len(ids))]
				if from == to {
					continue
				}
				amt := rand.Int64N(500) + 1
				_, err := e.ledger.Post(ctx, ledger.TransferRequest{
					IdempotencyKey: fmt.Sprintf("%s%d", e.prefix, seq.Add(1)),
					Kind:           "move", Currency: "USD",
					Legs: []ledger.Leg{{AccountID: from, Amount: -amt}, {AccountID: to, Amount: amt}},
				})
				if err != nil && !errors.Is(err, ledger.ErrInsufficientFunds) {
					t.Error(err)
				}
			}
		}()
	}
	wg.Wait()
	return ids
}

// drain runs `workers` relays at the same time until no account in accounts has pending rows.
func (e *env) drain(t *testing.T, r *outbox.Relay, workers int, accounts []string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	for {
		var wg sync.WaitGroup
		for range workers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if _, err := r.DrainOnce(ctx); err != nil {
					t.Error(err)
				}
			}()
		}
		wg.Wait()
		var pending int
		if err := e.pool.QueryRow(ctx, `SELECT count(*) FROM outbox
			WHERE published_at IS NULL AND partition_key = ANY($1)`, accounts).Scan(&pending); err != nil {
			t.Fatal(err)
		}
		if pending == 0 || t.Failed() {
			return
		}
		if ctx.Err() != nil {
			t.Fatalf("%d rows still pending", pending)
		}
	}
}

type seen struct {
	ev        *ledgerv1.EntryPosted
	partition int32
}

// consume reads the topic from the start until it has seen at least `want`
// events for accounts (duplicates included). Then it keeps reading for a
// short quiet time, so late duplicates are not missed.
func (e *env) consume(t *testing.T, accounts []string, want int) []seen {
	t.Helper()
	cl, err := kgo.NewClient(kgo.SeedBrokers(e.brokers...),
		kgo.ConsumeTopics(e.topic), kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()))
	if err != nil {
		t.Fatal(err)
	}
	defer cl.Close()
	mine := map[string]bool{}
	for _, a := range accounts {
		mine[a] = true
	}
	var out []seen
	deadline := time.Now().Add(60 * time.Second)
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		fetches := cl.PollFetches(ctx)
		cancel()
		n := 0
		fetches.EachRecord(func(r *kgo.Record) {
			ev, err := e.codec.Decode(r.Value)
			if err != nil {
				t.Fatalf("decode: %v", err)
			}
			if string(r.Key) != ev.GetAccountId() {
				t.Fatalf("record key %q != account %q", r.Key, ev.GetAccountId())
			}
			if mine[ev.GetAccountId()] {
				out = append(out, seen{ev, r.Partition})
				n++
			}
		})
		if len(out) >= want && n == 0 {
			return out
		}
	}
	t.Fatalf("consumed %d events for our accounts, want at least %d", len(out), want)
	return nil
}

func entryIDs(t *testing.T, pool *pgxpool.Pool, accounts []string) map[int64]bool {
	t.Helper()
	rows, err := pool.Query(context.Background(),
		`SELECT id FROM entries WHERE account_id::text = ANY($1)`, accounts)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	ids := map[int64]bool{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids[id] = true
	}
	return ids
}

// Several relay workers publish at the same time. Every entry arrives exactly
// once (no faults are injected), each account's events stay on one partition,
// and they arrive in increasing entry_id order.
func TestRelayPreservesPerAccountOrder(t *testing.T) {
	e := setup(t)
	accounts := e.workload(t, 6, 400)
	want := entryIDs(t, e.pool, accounts)
	e.drain(t, e.relay(outbox.Config{BatchSize: 25}), 4, accounts)

	got := e.consume(t, accounts, len(want))
	lastID := map[string]int64{}
	partition := map[string]int32{}
	gotIDs := map[int64]bool{}
	for _, s := range got {
		acct := s.ev.GetAccountId()
		if gotIDs[s.ev.GetEntryId()] {
			t.Fatalf("entry %d delivered twice without any fault", s.ev.GetEntryId())
		}
		gotIDs[s.ev.GetEntryId()] = true
		if p, ok := partition[acct]; ok && p != s.partition {
			t.Fatalf("account %s on partitions %d and %d", acct, p, s.partition)
		}
		partition[acct] = s.partition
		if s.ev.GetEntryId() <= lastID[acct] {
			t.Fatalf("account %s: entry %d after %d", acct, s.ev.GetEntryId(), lastID[acct])
		}
		lastID[acct] = s.ev.GetEntryId()
	}
	if len(gotIDs) != len(want) {
		t.Fatalf("got %d distinct entries, want %d", len(gotIDs), len(want))
	}
	for id := range want {
		if !gotIDs[id] {
			t.Fatalf("entry %d never published", id)
		}
	}
	t.Logf("%d entries over %d accounts, in order", len(want), len(accounts))
}

// The relay "crashes" after Kafka acked a batch but before marking it
// published, so the next run sends it again. Now Kafka has duplicates. The
// projector must still end with the same balances as the ledger.
func TestCrashAfterProduceIsAbsorbedByProjector(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	accounts := e.workload(t, 4, 200)
	want := entryIDs(t, e.pool, accounts)

	crash := errors.New("simulated crash before mark")
	crashing := e.relay(outbox.Config{AfterProduce: func() error { return crash }})
	if _, err := crashing.DrainOnce(ctx); !errors.Is(err, crash) {
		t.Fatalf("crashing relay: got %v", err)
	}
	e.drain(t, e.relay(outbox.Config{}), 2, accounts)

	all := e.consume(t, accounts, len(want)+1)
	dups := len(all) - len(want)
	if dups <= 0 {
		t.Fatalf("expected duplicates in Kafka after the crash, got %d records for %d entries", len(all), len(want))
	}

	// Run the projector over the topic until our accounts match the ledger.
	cl, err := kgo.NewClient(kgo.SeedBrokers(e.brokers...),
		kgo.ConsumerGroup(e.prefix+"projector"), kgo.ConsumeTopics(e.topic),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()),
		kgo.DisableAutoCommit(), kgo.BlockRebalanceOnPoll())
	if err != nil {
		t.Fatal(err)
	}
	defer cl.Close()
	runCtx, cancel := context.WithCancel(ctx)
	var stats atomic.Pointer[projector.Stats]
	done := make(chan error, 1)
	go func() {
		done <- projector.New(e.pool, e.codec, quiet).Run(runCtx, cl, func(s projector.Stats) { stats.Store(&s) })
	}()

	deadline := time.Now().Add(60 * time.Second)
	for {
		mismatch := ""
		for _, a := range accounts {
			ledgerBal, err := e.ledger.Balance(ctx, a)
			if err != nil {
				t.Fatal(err)
			}
			var projected int64
			_ = e.pool.QueryRow(ctx, `SELECT coalesce((SELECT balance FROM balance_projection
				WHERE account_id = $1::text::uuid), 0)`, a).Scan(&projected)
			if projected != ledgerBal {
				mismatch = fmt.Sprintf("account %s: projection %d, ledger %d", a, projected, ledgerBal)
				break
			}
		}
		s := stats.Load()
		if mismatch == "" && s != nil && s.Applied+s.Duplicates >= int64(len(all)) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("projection never converged: %s (stats %+v)", mismatch, s)
		}
		time.Sleep(100 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	s := stats.Load()
	if s.Duplicates == 0 {
		t.Fatal("projector saw no duplicates, so the test did not exercise dedup")
	}
	t.Logf("%d entries, %d duplicate records in Kafka; projector applied %d and skipped %d duplicates (includes other tests' accounts)",
		len(want), dups, s.Applied, s.Duplicates)
}

// The registry refuses a schema that changes the type of an existing field.
// So a breaking change in the producer fails when the schema is registered,
// instead of breaking the data that consumers read.
func TestSchemaRegistryRejectsBreakingChange(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	subject := events.Subject(e.topic)
	res := e.registry.SetCompatibility(ctx, sr.SetCompatibility{Level: sr.CompatBackward}, subject)
	for _, r := range res {
		if r.Err != nil {
			t.Fatal(r.Err)
		}
	}
	breaking := strings.Replace(protoSource(t), "int64 amount = 6;", "string amount = 6;", 1)
	check, err := e.registry.CheckCompatibility(ctx, subject, -1, sr.Schema{Schema: breaking, Type: sr.TypeProtobuf})
	if err != nil {
		t.Fatal(err)
	}
	if check.Is {
		t.Fatal("registry accepted retyping amount from int64 to string")
	}
	additive := strings.Replace(protoSource(t), "int64 posted_at_unix_micros = 8;",
		"int64 posted_at_unix_micros = 8;\n  string trip_id = 9;", 1)
	check, err = e.registry.CheckCompatibility(ctx, subject, -1, sr.Schema{Schema: additive, Type: sr.TypeProtobuf})
	if err != nil {
		t.Fatal(err)
	}
	if !check.Is {
		t.Fatalf("registry rejected an additive change: %v", check.Messages)
	}
}

func protoSource(t *testing.T) string {
	b, err := os.ReadFile("../../proto/ledger/v1/events.proto")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "int64 amount = 6;") || !strings.Contains(string(b), "int64 posted_at_unix_micros = 8;") {
		t.Fatal("proto changed; update this test's replacements")
	}
	return string(b)
}
