#!/usr/bin/env bash
# Reconciles the last DAYS (default 6) complete days of the 50M-entry
# benchmark database (make bench) against simulated settlement files.
# Reports and filed issues: docs/recon/bench/. Feeds: .cache/recon-bench/feeds.
set -euo pipefail
cd "$(dirname "$0")/.."
days=${DAYS:-6}
uid="$(id -u):$(id -g)"
docker run --rm --user "$uid" -v "$PWD":/src -w /src -e HOME=/tmp \
  -e GOMODCACHE=/src/.cache/mod -e GOCACHE=/src/.cache/build golang:1.26 \
  go build -o .cache/bin/ ./cmd/reconcile ./cmd/processor-sim
run() {
  docker run --rm --network host --user "$uid" -v "$PWD":/src -w /src \
    -e DATABASE_URL='postgres://ledger:ledger@localhost:55432/ledger_bench?sslmode=disable' golang:1.26 "$@"
}
for i in $(seq "$days" -1 1); do
  d=$(date -u -d "$i days ago" +%F)
  run .cache/bin/processor-sim -date "$d" -dir .cache/recon-bench/feeds >/dev/null
  start=$(date +%s%N)
  run .cache/bin/reconcile -date "$d" -feeds .cache/recon-bench/feeds -reports docs/recon/bench || true
  echo "  $(( ($(date +%s%N) - start) / 1000000 )) ms including container start"
done
