#!/usr/bin/env bash
# Usage: loadtest/run.sh <scenario> <name> [KEY=VALUE ...]
#   scenario: quotes | quotes_grpc | trips
#   name:     results go to docs/bench/load/<name>.json
#   KEY=VALUE pairs go to k6 (RATE, DURATION, ...); PRICING_CACHE and LOG_LEVEL also go to fared.
#   SAVE_LOGS=<file> in the environment keeps fared's log.
# Builds the binaries, starts ledgerd and fared on the Docker host network
# (so k6, the servers and Postgres/Redis talk over the same loopback),
# runs k6, then stops the servers.
set -euo pipefail
cd "$(dirname "$0")/.."
scenario=$1 name=$2; shift 2
uid="$(id -u):$(id -g)"
db='postgres://ledger:ledger@localhost:55432/ledger?sslmode=disable'
cache=on loglevel=info k6env=()
for kv in "$@"; do
  case $kv in PRICING_CACHE=*) cache=${kv#*=} ;; LOG_LEVEL=*) loglevel=${kv#*=} ;; esac
  k6env+=(-e "$kv")
done

docker run --rm --user "$uid" -v "$PWD":/src -w /src -e HOME=/tmp \
  -e GOMODCACHE=/src/.cache/mod -e GOCACHE=/src/.cache/build golang:1.26 \
  go build -o .cache/bin/ ./cmd/ledgerd ./cmd/fared

cleanup() {
  if [[ -n ${SAVE_LOGS:-} ]]; then docker logs lt-fared > "$SAVE_LOGS" 2>&1 || true; fi
  docker rm -f lt-ledgerd lt-fared >/dev/null 2>&1 || true
}
trap cleanup EXIT
cleanup
run() { # name, binary, env...
  local n=$1 bin=$2; shift 2
  docker run -d --name "$n" --network host --user "$uid" -v "$PWD":/src -w /src \
    -e DATABASE_URL="$db" "$@" golang:1.26 "/src/.cache/bin/$bin" >/dev/null
}
run lt-ledgerd ledgerd -e LISTEN_ADDR=:8080
run lt-fared fared -e REDIS_ADDR=localhost:26379 -e PRICING_CACHE="$cache" -e LOG_LEVEL="$loglevel"
for _ in $(seq 60); do
  if docker run --rm --network host curlimages/curl -sf localhost:8080/healthz -o /dev/null &&
     docker run --rm --network host curlimages/curl -sf localhost:8081/healthz -o /dev/null; then break; fi
  sleep 1
done

mkdir -p docs/bench/load
docker run --rm --network host --user "$uid" -v "$PWD/loadtest":/scripts:ro \
  -v "$PWD/docs/bench/load":/out -e NAME="$name" "${k6env[@]}" \
  grafana/k6:latest run --quiet "/scripts/$scenario.js"
