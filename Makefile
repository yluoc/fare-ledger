DATABASE_URL ?= postgres://ledger:ledger@localhost:55432/ledger?sslmode=disable
KAFKA_BROKERS ?= localhost:29092
SCHEMA_REGISTRY_URL ?= http://localhost:28081

# Go runs in a container, so a local toolchain is optional. If you install Go,
# run `GO=go make test`.
GO ?= docker run --rm --network host --user $(shell id -u):$(shell id -g) \
	-v $(CURDIR):/src -w /src \
	-e HOME=/tmp -e GOMODCACHE=/src/.cache/mod -e GOCACHE=/src/.cache/build \
	-e DATABASE_URL=$(DATABASE_URL) -e KAFKA_BROKERS=$(KAFKA_BROKERS) \
	-e SCHEMA_REGISTRY_URL=$(SCHEMA_REGISTRY_URL) \
	golang:1.26 go

.PHONY: up down test test-unit run relay projector proto tidy vet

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

# Relay and projector only make outbound connections, so host networking is fine.
relay: up
	$(GO) run ./cmd/outbox-relay

projector: up
	$(GO) run ./cmd/balance-projector

# Regenerates gen/ from proto/ (generated code is committed).
proto:
	docker run --rm --user $(shell id -u):$(shell id -g) -e HOME=/tmp \
		-v $(CURDIR):/workspace -w /workspace bufbuild/buf:latest generate
