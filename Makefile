DATABASE_URL ?= postgres://ledger:ledger@localhost:55432/ledger?sslmode=disable
KAFKA_BROKERS ?= localhost:29092
SCHEMA_REGISTRY_URL ?= http://localhost:28081
REDIS_ADDR ?= localhost:26379

# Go runs in a container, so you don't need Go installed. If you install Go,
# run `GO=go make test`.
# Generated output (benchmarks, load tests, chaos runs, reconciliation) goes to
# out/, which is not committed; the important numbers are in docs/.
RUN = docker run --rm --network host --user $(shell id -u):$(shell id -g) \
	-v $(CURDIR):/src -w /src \
	-e HOME=/tmp -e GOMODCACHE=/src/.cache/mod -e GOCACHE=/src/.cache/build \
	-e DATABASE_URL=$(DATABASE_URL) -e KAFKA_BROKERS=$(KAFKA_BROKERS) \
	-e SCHEMA_REGISTRY_URL=$(SCHEMA_REGISTRY_URL) -e REDIS_ADDR=$(REDIS_ADDR) \
	golang:1.26
GO ?= $(RUN) go

.PHONY: up down test test-unit run fared relay projector maint proto tidy vet bench loadtest chaos recon recon-bench

up:
	docker compose up -d --wait

down:
	docker compose down

tidy:
	$(GO) mod tidy

vet:
	$(GO) vet ./...

test-unit: DATABASE_URL=
test-unit: KAFKA_BROKERS=
test-unit: REDIS_ADDR=
test-unit:
	$(GO) test ./...

test: up
	$(GO) test -race -count=1 ./...

# Publishes :8080 (Docker Desktop's host network is not reachable from WSL).
run: up
	docker run --rm -p 8080:8080 --user $(shell id -u):$(shell id -g) \
		-v $(CURDIR):/src -w /src \
		-e HOME=/tmp -e GOMODCACHE=/src/.cache/mod -e GOCACHE=/src/.cache/build \
		-e DATABASE_URL=postgres://ledger:ledger@host.docker.internal:55432/ledger?sslmode=disable \
		golang:1.26 go run ./cmd/ledgerd

# gRPC on :9090, REST gateway on :8081 (ports published, as for `run`).
fared: up
	docker run --rm -p 9090:9090 -p 8081:8081 --user $(shell id -u):$(shell id -g) \
		-v $(CURDIR):/src -w /src \
		-e HOME=/tmp -e GOMODCACHE=/src/.cache/mod -e GOCACHE=/src/.cache/build \
		-e DATABASE_URL=postgres://ledger:ledger@host.docker.internal:55432/ledger?sslmode=disable \
		-e REDIS_ADDR=host.docker.internal:26379 \
		golang:1.26 go run ./cmd/fared

# Relay and projector only connect out (nothing connects to them), so host
# networking is fine.
relay: up
	$(GO) run ./cmd/outbox-relay

projector: up
	$(GO) run ./cmd/balance-projector

# Builds gen/ again from proto/ (the generated code is committed).
proto:
	docker run --rm --user $(shell id -u):$(shell id -g) -e HOME=/tmp \
		-v $(CURDIR):/workspace -w /workspace bufbuild/buf:latest generate

# Keeps balance checkpoints of busy accounts up to date.
maint: up
	$(GO) run ./cmd/ledger-maint

# Query benchmarks on a separate 50M-entry database (about 15 minutes; needs
# ~15 GB of disk). Results: out/bench/{baseline,tuned,partitioned}.json.
BENCH_DATABASE_URL ?= postgres://ledger:ledger@localhost:55432/ledger_bench?sslmode=disable
BENCH = docker run --rm --network host --user $(shell id -u):$(shell id -g) -v $(CURDIR):/src -w /src \
	-e BENCH_DATABASE_URL=$(BENCH_DATABASE_URL) golang:1.26 /src/.cache/bin/ledger-bench
bench: up
	$(GO) build -o /src/.cache/bin/ledger-bench ./cmd/ledger-bench
	docker compose exec -T postgres psql -U ledger -c 'DROP DATABASE IF EXISTS ledger_bench' -c 'CREATE DATABASE ledger_bench'
	$(BENCH) seed -entries 50000000
	$(BENCH) explain -label baseline
	$(BENCH) migrate
	$(BENCH) checkpoints
	$(BENCH) explain -label tuned
	$(BENCH) partition
	$(BENCH) explain -label partitioned -table entries_by_month

# Load tests (k6). e.g. make loadtest SCENARIO=quotes NAME=quotes-cache-on ARGS="RATE=2000"
SCENARIO ?= quotes
NAME ?= $(SCENARIO)
loadtest: up
	loadtest/run.sh $(SCENARIO) $(NAME) $(ARGS)

# Fault injection against a separate primary+standby stack (docs/chaos.md).
# SCENARIO: baseline app-crash db-stall kafka-restart kafka-unsafe
#           failover-sync failover-async everything
DURATION ?= 60
chaos:
	chaos/run.sh $(SCENARIO) $(DURATION)

# Nightly reconciliation (docs/reconciliation.md) for DATE (default
# yesterday), against a settlement file from the processor simulator.
# The binaries run directly, not with `go run`: `go run` would turn
# reconcile's exit status 3 ("issue filed") into a failure.
DATE ?= $(shell date -u -d yesterday +%F)
RECON_OUT ?= out/recon
recon: up
	$(GO) build -o .cache/bin/ ./cmd/reconcile ./cmd/processor-sim
	$(RUN) .cache/bin/processor-sim -date $(DATE) -dir $(RECON_OUT)/feeds
	$(RUN) .cache/bin/reconcile -date $(DATE) -feeds $(RECON_OUT)/feeds -reports $(RECON_OUT)/reports; \
		rc=$$?; [ $$rc -eq 0 ] || [ $$rc -eq 3 ]

# Reconcile the last 6 complete days of the 50M benchmark database (make bench).
recon-bench:
	for i in 6 5 4 3 2 1; do \
		$(MAKE) --no-print-directory recon DATE=$$(date -u -d "$$i days ago" +%F) \
			DATABASE_URL=$(BENCH_DATABASE_URL) RECON_OUT=out/recon-bench || exit 1; \
	done
