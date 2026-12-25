-- M6: nightly reconciliation. Every night we compare the ledger's money that
-- goes to or from the processor (processor_clearing entries) with the
-- processor's settlement files. These tables hold the working state of the
-- reconciliation. They are not part of the ledger, so their rows are updated
-- in place as items get matched.

-- One row is one money movement, as seen by one side. On the ledger side it
-- is one processor_clearing entry. On the processor side it is one row of a
-- settlement file.
CREATE TABLE recon_items (
    id            bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    side          text        NOT NULL CHECK (side IN ('ledger', 'processor')),
    -- Entry ID (ledger) or processor transaction ID (processor).
    source_id     text        NOT NULL,
    -- The value used to match the two sides: the ledger idempotency key.
    -- It is the same as the merchant reference we sent to the processor.
    match_key     text        NOT NULL,
    -- Signed amount, as it should look on the processor_clearing account.
    -- So both items of a matched pair have the same amount.
    amount        bigint      NOT NULL,
    currency      char(3)     NOT NULL,
    -- Ledger: the UTC date the entry was posted. Processor: settlement date.
    business_date date        NOT NULL,
    detail        jsonb       NOT NULL DEFAULT '{}',
    status        text        NOT NULL DEFAULT 'open'
                              CHECK (status IN ('open', 'matched', 'break')),
    break_type    text        CHECK (break_type IN ('missing_in_processor', 'missing_in_ledger',
                                     'amount_mismatch', 'duplicate_in_processor',
                                     'unbooked_chargeback', 'duplicate_in_ledger')),
    matched_with  bigint      REFERENCES recon_items (id),
    -- Run dates: when the item was first seen, when it became a break, and
    -- when it was matched or closed.
    opened_on     date        NOT NULL,
    broke_on      date,
    closed_on     date,
    UNIQUE (side, source_id),
    -- A break must always have a break_type. If a matched item was a break
    -- before (it was resolved late), it keeps that break_type.
    CHECK (status <> 'break' OR break_type IS NOT NULL)
);

CREATE INDEX recon_items_unmatched_idx ON recon_items (business_date) WHERE status <> 'matched';
CREATE INDEX recon_items_key_idx ON recon_items (match_key);

-- One row per business date that was reconciled. Running the same date
-- again updates its row.
CREATE TABLE recon_runs (
    business_date date        PRIMARY KEY,
    ran_at        timestamptz NOT NULL DEFAULT now(),
    report        jsonb       NOT NULL,
    -- Where the issue for this date was filed. Kept so that a re-run never
    -- files the issue twice.
    issue_ref     text
);
