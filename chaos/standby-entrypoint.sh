#!/bin/bash
# Clones the primary with pg_basebackup on first start, then runs as a hot
# standby. -R writes primary_conninfo and standby.signal; -C -S creates a
# replication slot so the primary keeps WAL the standby has not received.
set -euo pipefail
if [ ! -s "$PGDATA/PG_VERSION" ]; then
  until pg_isready -h pg-primary -U ledger -q; do sleep 1; done
  mkdir -p "$PGDATA" && chown postgres "$PGDATA" && chmod 700 "$PGDATA"
  gosu postgres env PGPASSWORD=replicator pg_basebackup -h pg-primary -U replicator \
    -D "$PGDATA" -R -X stream -C -S standby1
fi
exec gosu postgres postgres "$@"
