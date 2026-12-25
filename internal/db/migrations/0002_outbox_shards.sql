-- Split the outbox into shards for the relay. Each row gets a fixed shard,
-- computed from its partition key (the account ID). A relay worker publishes
-- a shard only while it holds that shard's advisory lock. So one account's
-- events are always published by only one worker at a time, oldest first.
-- This keeps each account's events in order, no matter how many workers
-- run. The shard count (16) must match outbox.NumShards in Go.
ALTER TABLE outbox ADD COLUMN shard smallint NOT NULL
    GENERATED ALWAYS AS (((hashtext(partition_key) & 2147483647) % 16)::smallint) STORED;

DROP INDEX outbox_unpublished_idx;
CREATE INDEX outbox_pending_idx ON outbox (shard, id) WHERE published_at IS NULL;

-- Read model (a copy of the data, shaped for fast reads), built by the
-- balance projector from ledger.entry_posted events. It is a cache rebuilt
-- from Kafka. It is not the source of truth; the ledger is.
CREATE TABLE balance_projection (
    account_id      uuid        PRIMARY KEY,
    balance         bigint      NOT NULL,
    entries_applied bigint      NOT NULL,
    updated_at      timestamptz NOT NULL DEFAULT now()
);

-- IDs of the entries the projector has already applied. Kafka delivery is
-- at-least-once (the same event can come more than once). So the projector
-- inserts the entry ID here first, and adds the amount only if the insert
-- succeeded (the ID was new).
CREATE TABLE projector_applied_entries (
    entry_id   bigint      PRIMARY KEY,
    applied_at timestamptz NOT NULL DEFAULT now()
);
