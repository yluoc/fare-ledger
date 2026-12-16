DATABASE_URL ?= postgres://ledger:ledger@localhost:55432/ledger?sslmode=disable

# Go runs in a container, so a local toolchain is optional. If you install Go,
# run `GO=go make test`.
GO ?= docker run --rm --network host --user $(shell id -u):$(shell id -g) \
	-v $(CURDIR):/src -w /src \
	-e HOME=/tmp -e GOMODCACHE=/src/.cache/mod -e GOCACHE=/src/.cache/build \
	-e DATABASE_URL=$(DATABASE_URL) \
	golang:1.25 go

.PHONY: up down test test-unit run tidy vet

up:
	docker compose up -d --wait

down:
	docker compose down

tidy:
	$(GO) mod tidy

vet:
	$(GO) vet ./...

test-unit: DATABASE_URL=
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
		golang:1.25 go run ./cmd/ledgerd
