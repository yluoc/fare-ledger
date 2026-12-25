-- Core tables of the double-entry ledger. Double-entry means every
-- transaction moves money between at least two accounts, and its entries
-- always add up to zero.
-- Amounts are signed integers in minor units (cents). A positive amount
-- makes an account's balance go up, a negative one makes it go down. In
-- every transaction, the entries add up to zero for each currency.

CREATE TABLE accounts (
    id             uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    kind           text        NOT NULL CHECK (kind IN (
                       'rider_wallet', 'driver_payable', 'platform_revenue',
                       'promo_expense', 'processor_clearing')),
    currency       char(3)     NOT NULL CHECK (currency ~ '^[A-Z]{3}$'),
    allow_negative boolean     NOT NULL DEFAULT false,
    created_at     timestamptz NOT NULL DEFAULT now(),
    UNIQUE (id, currency) -- the entries FK below points at this
);

CREATE TABLE transactions (
    id              uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    idempotency_key text        NOT NULL UNIQUE,
    request_hash    bytea       NOT NULL,
    kind            text        NOT NULL,
    currency        char(3)     NOT NULL,
    created_at      timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE entries (
    id             bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    transaction_id uuid        NOT NULL REFERENCES transactions (id),
    account_id     uuid        NOT NULL,
    amount         bigint      NOT NULL CHECK (amount <> 0),
    currency       char(3)     NOT NULL,
    created_at     timestamptz NOT NULL DEFAULT now(),
    -- An entry can only be in its account's currency.
    FOREIGN KEY (account_id, currency) REFERENCES accounts (id, currency)
);

-- A plain index, on purpose. The covering and partitioned versions are the
-- "after" part of the query-tuning write-up (docs/design.md, milestone M4).
CREATE INDEX entries_account_id_idx     ON entries (account_id);
CREATE INDEX entries_transaction_id_idx ON entries (transaction_id);

-- Every transaction must balance (its entries must add up to zero). The
-- check runs at COMMIT, so all legs can be inserted first. It is a safety
-- net that catches bugs in the application code.
CREATE FUNCTION check_transaction_balanced() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    bad_currency char(3);
BEGIN
    SELECT currency INTO bad_currency
    FROM entries
    WHERE transaction_id = NEW.transaction_id
    GROUP BY currency
    HAVING sum(amount) <> 0
    LIMIT 1;
    IF FOUND THEN
        RAISE EXCEPTION 'transaction % does not balance in %',
            NEW.transaction_id, bad_currency
            USING ERRCODE = 'check_violation';
    END IF;
    RETURN NULL;
END $$;

CREATE CONSTRAINT TRIGGER entries_balanced -- a special trigger whose timing can be postponed (推迟).
    AFTER INSERT ON entries
    -- DEFERRABLE: the check is allowed to be postponed until commit
    -- INITIALLY DEFERRED: it is postponed by default, with no need to ask for it each time
    DEFERRABLE INITIALLY DEFERRED
    FOR EACH ROW EXECUTE FUNCTION check_transaction_balanced();

-- Ledger history is append-only: rows are never updated or deleted. To fix
-- a mistake, post a new transaction that reverses it.
CREATE FUNCTION forbid_mutation() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION '% is append-only', TG_TABLE_NAME
        USING ERRCODE = 'insufficient_privilege';
END $$;

CREATE TRIGGER entries_append_only
    BEFORE UPDATE OR DELETE ON entries
    FOR EACH ROW EXECUTE FUNCTION forbid_mutation();

CREATE TRIGGER transactions_append_only
    BEFORE UPDATE OR DELETE ON transactions
    FOR EACH ROW EXECUTE FUNCTION forbid_mutation();

-- Transactional outbox: rows are written in the same DB transaction as the
-- entries. A separate process (the relay) then sends them to Kafka
-- (milestone M2).
CREATE TABLE outbox (
    id            bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    topic         text        NOT NULL,
    partition_key text        NOT NULL,
    payload       jsonb       NOT NULL,
    created_at    timestamptz NOT NULL DEFAULT now(),
    published_at  timestamptz
);

CREATE INDEX outbox_unpublished_idx ON outbox (id) WHERE published_at IS NULL;
