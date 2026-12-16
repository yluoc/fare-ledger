// Command chaos drives the M5 fault-injection runs (see chaos/run.sh and
// docs/chaos.md). It has two halves:
//
//	chaos workload -out client.jsonl -duration 90s   # trips over gRPC, retrying through faults
//	chaos verify   -client client.jsonl -out report.json
//
// The workload behaves like a careful client: every call that fails with a
// transient error is retried with the same idempotency key (or, for capture
// and void, the same charge) until it gets a definite answer or a 90 s budget
// runs out. It writes what it believes happened, one JSON line per trip.
//
// The verifier compares that belief with Postgres, the projector's read model
// and the Kafka topic once the faults have stopped, and exits non-zero if any
// money invariant is broken.
//
// Env: DATABASE_URL, FARE_ADDR, KAFKA_BROKERS, SCHEMA_REGISTRY_URL.
package main

import (
	"fmt"
	"os"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: chaos workload|verify [flags]")
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "workload":
		err = workload(os.Args[2:])
	case "verify":
		var ok bool
		ok, err = verify(os.Args[2:])
		if err == nil && !ok {
			os.Exit(1)
		}
	default:
		err = fmt.Errorf("unknown command %q", os.Args[1])
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "chaos:", err)
		os.Exit(2)
	}
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}
