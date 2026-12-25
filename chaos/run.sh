#!/usr/bin/env bash
# Usage: chaos/run.sh <scenario> [duration-seconds]
#
#   baseline        no faults (control run)
#   app-crash       SIGKILL fared, the relay or the projector every 3-8 s
#   db-stall        freeze the Postgres primary (docker pause) for 5 s every 15 s
#   kafka-restart   kill Redpanda for 5 s every 30 s
#   failover-sync   a third of the way in, the standby falls 3 s behind, the
#                   primary is killed, the standby becomes the new primary
#                   (synchronous replication)
#   failover-async  the same with asynchronous replication (the Postgres default)
#   everything      app-crash + db-stall + kafka-restart together, then failover-sync
#   kafka-unsafe    kafka-restart, but Redpanda says "ok" (acks) before it writes
#                   to disk with fsync (dev-container defaults); verifies,
#                   publishes again from the outbox, verifies again
#
# Starts a new chaos stack (chaos/docker-compose.yml), runs the workload
# while adding the faults, lets the system recover, runs the verifier and
# removes the stack (KEEP=1 keeps it). Results: out/chaos/<scenario>.*
set -euo pipefail
cd "$(dirname "$0")/.."
scenario=${1:?scenario}
duration=${2:-90}
out=out/chaos
mkdir -p "$out"
export UIDGID="$(id -u):$(id -g)"
sync=on
[[ $scenario == failover-async ]] && sync=off
export KAFKA_PROFILE=durable KAFKA_BYPASS_FSYNC=false
[[ $scenario == kafka-unsafe ]] && KAFKA_PROFILE=unsafe KAFKA_BYPASS_FSYNC=true
dc() { docker compose -p fareledger-chaos -f chaos/docker-compose.yml "$@"; }
# Faults use plain docker, not compose: `compose start` also starts the
# services a service depends on. An early version of this script brought the
# killed primary back that way, as a second primary that took writes
# (docs/chaos.md).
ctr() { echo "fareledger-chaos-$1-1"; }
log() { echo "$(date +%T) $*" | tee -a "$out/$scenario-faults.log"; }

docker run --rm --user "$UIDGID" -v "$PWD":/src -w /src -e HOME=/tmp \
  -e GOMODCACHE=/src/.cache/mod -e GOCACHE=/src/.cache/build golang:1.26 \
  go build -o .cache/bin/ ./cmd/chaos ./cmd/fared ./cmd/outbox-relay ./cmd/balance-projector

: > "$out/$scenario-faults.log"
dc down -v --remove-orphans >/dev/null 2>&1 || true
[[ ${KEEP:-} == 1 ]] || trap 'dc down -v --remove-orphans >/dev/null 2>&1 || true' EXIT
log "stack up"
dc up -d --wait --quiet-pull >/dev/null 2>&1
psql_primary() { dc exec -T pg-primary psql -U ledger -d ledger -qAtc "$1"; }
if [[ $sync == on ]]; then
  psql_primary "ALTER SYSTEM SET synchronous_standby_names = '*'" >/dev/null
  psql_primary "SELECT pg_reload_conf()" >/dev/null
fi
for _ in $(seq 30); do
  state=$(psql_primary "SELECT sync_state FROM pg_stat_replication")
  [[ $state == sync || ($sync == off && $state == async) ]] && break
  sleep 1
done
log "replication: standby is ${state:-missing}"
[[ -n $state ]] || exit 1

dc run --rm -T harness /src/.cache/bin/chaos workload \
  -out "/src/$out/$scenario-client.jsonl" -duration "${duration}s" > "$out/$scenario-workload.log" 2>&1 &
wl=$!
until grep -q "setup done" "$out/$scenario-workload.log"; do
  kill -0 $wl 2>/dev/null || { cat "$out/$scenario-workload.log"; exit 1; }
  sleep 0.5
done
log "workload running for ${duration}s"
end=$((SECONDS + duration))

crash_loop() {
  while ((SECONDS < end)); do
    sleep $((3 + RANDOM % 6))
    local svc=(fared fared relay projector); svc=${svc[RANDOM % 4]}
    log "kill -9 $svc"
    docker kill -s KILL "$(ctr "$svc")" >/dev/null 2>&1 || true
    # restart: always brings it back; start does nothing if it is already back.
    sleep 1; docker start "$(ctr "$svc")" >/dev/null 2>&1 || true
  done
}
stall_loop() {
  while ((SECONDS < end - 10)); do
    sleep 10
    log "pause pg-primary"; docker pause "$(ctr pg-primary)" >/dev/null
    sleep 5
    docker unpause "$(ctr pg-primary)" >/dev/null; log "unpause pg-primary"
  done
}
kafka_loop() {
  while ((SECONDS < end - 10)); do
    sleep 25
    log "kill redpanda"; docker kill -s KILL "$(ctr redpanda)" >/dev/null
    sleep 5
    docker start "$(ctr redpanda)" >/dev/null; log "start redpanda"
  done
}
failover() { # at: seconds into the run
  sleep "$1"
  # First the standby falls 3 s behind (a short network problem or a slow
  # disk), as can happen when a primary really dies. Synchronous commits wait
  # for those 3 s; asynchronous ones are still confirmed to the client.
  log "pause pg-standby (replication lag)"
  docker pause "$(ctr pg-standby)" >/dev/null
  sleep 3
  log "kill -9 pg-primary"
  docker kill -s KILL "$(ctr pg-primary)" >/dev/null
  docker unpause "$(ctr pg-standby)" >/dev/null
  # Fencing: the old primary must never come back as a primary. Here we do it
  # by removing the container (this stack's STONITH, "shoot the other node");
  # Patroni and similar tools use a leader lock instead.
  docker rm -f "$(ctr pg-primary)" >/dev/null
  sleep 2
  docker exec "$(ctr pg-standby)" psql -U ledger -d ledger -qAtc "SELECT pg_promote()" >/dev/null
  log "old primary fenced; pg-standby promoted"
}

pids=()
case $scenario in
  baseline) ;;
  app-crash) crash_loop & pids+=($!) ;;
  db-stall) stall_loop & pids+=($!) ;;
  kafka-restart|kafka-unsafe) kafka_loop & pids+=($!) ;;
  failover-sync|failover-async) failover $((duration / 3)) & pids+=($!) ;;
  everything)
    crash_loop & pids+=($!)
    kafka_loop & pids+=($!)
    end_stall=$((duration * 2 / 3 - 5))
    (end=$((SECONDS + end_stall)); stall_loop) & pids+=($!)
    failover $((duration * 2 / 3)) & pids+=($!)
    ;;
  *) echo "unknown scenario $scenario" >&2; exit 2 ;;
esac

wait $wl || { log "workload failed"; cat "$out/$scenario-workload.log"; exit 1; }
for p in "${pids[@]}"; do wait "$p" || true; done
log "workload done; faults stopped; verifying"
# A paused or killed dependency must be running again before we verify.
docker unpause "$(ctr pg-primary)" >/dev/null 2>&1 || true
for c in redpanda fared relay projector; do docker start "$(ctr $c)" >/dev/null 2>&1 || true; done

set +e
if [[ $scenario == kafka-unsafe ]]; then
  dc run --rm -T harness /src/.cache/bin/chaos verify -drain-wait 30s \
    -client "/src/$out/$scenario-client.jsonl" -out "/src/$out/$scenario-before-repair.json" \
    > "$out/$scenario-before-repair.txt"
  log "before repair: $(head -2 "$out/$scenario-before-repair.txt" | tail -1)"
  log "projector: $(dc logs projector 2>&1 | grep -c 'lost acknowledged records') data-loss alerts"
  log "repair: outbox-relay republish -since $((duration + 120))s"
  dc run --rm -T harness /src/.cache/bin/outbox-relay republish -since "$((duration + 120))s" 2>&1 | tail -1 | tee -a "$out/$scenario-faults.log"
fi
dc run --rm -T harness /src/.cache/bin/chaos verify \
  -client "/src/$out/$scenario-client.jsonl" -out "/src/$out/$scenario.json" | tee "$out/$scenario.txt"
rc=${PIPESTATUS[0]}
log "verify exit $rc"
exit "$rc"
