-- M6: nightly reconciliation of the ledger's processor-facing money
-- (processor_clearing entries) against the processor's settlement files.
-- These tables are the reconciliation's working state, not part of the
-- ledger: they are updated in place as items get matched.

-- One row per money movement as seen by one side. The ledger side is one
-- processor_clearing entry; the processor side is one settlement-file row.
CREATE TABLE recon_items (
    id            bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    side          text        NOT NULL CHECK (side IN ('ledger', 'processor')),
    -- Entry ID (ledger) or processor transaction ID (processor).
    source_id     text        NOT NULL,
    -- What the two sides are matched on: the ledger idempotency key, which
    -- is the merchant reference the processor was sent.
    match_key     text        NOT NULL,
    -- Signed amount as it should appear on the processor_clearing account,
    -- so a matched pair has equal amounts.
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
    -- Run dates: first seen, became a break, matched or closed.
    opened_on     date        NOT NULL,
    broke_on      date,
    closed_on     date,
    UNIQUE (side, source_id),
    -- A break always says what kind; a matched item keeps the type it had as
    -- a break, if it was one (resolved late).
    CHECK (status <> 'break' OR break_type IS NOT NULL)
);

CREATE INDEX recon_items_unmatched_idx ON recon_items (business_date) WHERE status <> 'matched';
CREATE INDEX recon_items_key_idx ON recon_items (match_key);

-- One row per reconciled business date; re-running a date updates it.
CREATE TABLE recon_runs (
    business_date date        PRIMARY KEY,
    ran_at        timestamptz NOT NULL DEFAULT now(),
    report        jsonb       NOT NULL,
    -- Where the issue for this date was filed, so a re-run never files twice.
    issue_ref     text
);
