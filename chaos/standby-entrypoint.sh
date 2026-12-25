#!/bin/bash
# On first start, copies the primary with pg_basebackup, then runs as a hot
# standby (a copy that can serve reads). -R writes primary_conninfo and
# standby.signal; -C -S creates a replication slot, so the primary keeps any
# WAL the standby has not received yet.
set -euo pipefail
if [ ! -s "$PGDATA/PG_VERSION" ]; then
  until pg_isready -h pg-primary -U ledger -q; do sleep 1; done
  mkdir -p "$PGDATA" && chown postgres "$PGDATA" && chmod 700 "$PGDATA"
  gosu postgres env PGPASSWORD=replicator pg_basebackup -h pg-primary -U replicator \
    -D "$PGDATA" -R -X stream -C -S standby1
fi
exec gosu postgres postgres "$@"
