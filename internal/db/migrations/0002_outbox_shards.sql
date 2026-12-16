-- Outbox sharding for the relay. Each row gets a fixed shard derived from its
-- partition key (the account ID). A relay worker publishes a shard only while
-- holding that shard's advisory lock, so one account's events are always
-- published by one worker at a time, oldest first: per-account order holds
-- with any number of workers. The shard count (16) must match
-- outbox.NumShards in Go.
ALTER TABLE outbox ADD COLUMN shard smallint NOT NULL
    GENERATED ALWAYS AS (((hashtext(partition_key) & 2147483647) % 16)::smallint) STORED;

DROP INDEX outbox_unpublished_idx;
CREATE INDEX outbox_pending_idx ON outbox (shard, id) WHERE published_at IS NULL;

-- Read model built by the balance projector from ledger.entry_posted events.
-- It is a cache rebuilt from Kafka, not the source of truth: the ledger is.
CREATE TABLE balance_projection (
    account_id      uuid        PRIMARY KEY,
    balance         bigint      NOT NULL,
    entries_applied bigint      NOT NULL,
    updated_at      timestamptz NOT NULL DEFAULT now()
);

-- Entry IDs the projector has applied. Kafka delivery is at-least-once, so the
-- projector inserts here first and applies the amount only if the insert won.
CREATE TABLE projector_applied_entries (
    entry_id   bigint      PRIMARY KEY,
    applied_at timestamptz NOT NULL DEFAULT now()
);
