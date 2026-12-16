-- Fare service and payments.

-- Hold accounts: authorized-but-not-captured money. One per wallet (not one
-- shared account) so authorizations for different riders never contend on
-- the same locked ledger row.
ALTER TABLE accounts DROP CONSTRAINT accounts_kind_check;
ALTER TABLE accounts ADD CONSTRAINT accounts_kind_check CHECK (kind IN (
    'rider_wallet', 'rider_hold', 'driver_payable', 'platform_revenue',
    'promo_expense', 'processor_clearing'));

CREATE TABLE wallet_holds (
    wallet_account_id uuid PRIMARY KEY REFERENCES accounts (id),
    hold_account_id   uuid NOT NULL UNIQUE REFERENCES accounts (id)
);

-- Platform-owned accounts looked up by name, e.g. 'platform_revenue:USD'.
CREATE TABLE system_accounts (
    name       text PRIMARY KEY,
    account_id uuid NOT NULL UNIQUE REFERENCES accounts (id)
);

-- Versioned pricing rules. A change is a new version; old versions stay, so
-- every charge can say exactly which rule priced it.
CREATE TABLE pricing_rules (
    region         text        NOT NULL,
    version        int         NOT NULL CHECK (version > 0),
    currency       char(3)     NOT NULL CHECK (currency ~ '^[A-Z]{3}$'),
    base_fare      bigint      NOT NULL CHECK (base_fare >= 0),
    per_km         bigint      NOT NULL CHECK (per_km >= 0),
    per_minute     bigint      NOT NULL CHECK (per_minute >= 0),
    minimum_fare   bigint      NOT NULL CHECK (minimum_fare > 0),
    booking_fee    bigint      NOT NULL CHECK (booking_fee >= 0),
    max_surge_bps  int         NOT NULL CHECK (max_surge_bps BETWEEN 10000 AND 100000),
    commission_bps int         NOT NULL CHECK (commission_bps BETWEEN 0 AND 10000),
    effective_from timestamptz NOT NULL DEFAULT now(),
    created_at     timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (region, version)
);

CREATE TRIGGER pricing_rules_append_only
    BEFORE UPDATE OR DELETE ON pricing_rules
    FOR EACH ROW EXECUTE FUNCTION forbid_mutation();

CREATE TABLE promos (
    code            text        PRIMARY KEY,
    -- Below 100%, so a rider always pays at least one minor unit and every
    -- charge has a non-zero hold.
    percent_off_bps int         NOT NULL CHECK (percent_off_bps BETWEEN 1 AND 9999),
    max_discount    bigint      NOT NULL CHECK (max_discount > 0),
    currency        char(3)     NOT NULL,
    valid_from      timestamptz NOT NULL DEFAULT now(),
    valid_until     timestamptz NOT NULL,
    created_at      timestamptz NOT NULL DEFAULT now()
);

-- Fare services LISTEN on this channel and reload their in-process cache.
CREATE FUNCTION notify_pricing_changed() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    PERFORM pg_notify('pricing_changed', TG_TABLE_NAME);
    RETURN NULL;
END $$;

CREATE TRIGGER pricing_rules_notify AFTER INSERT ON pricing_rules
    FOR EACH STATEMENT EXECUTE FUNCTION notify_pricing_changed();
CREATE TRIGGER promos_notify AFTER INSERT OR UPDATE OR DELETE ON promos
    FOR EACH STATEMENT EXECUTE FUNCTION notify_pricing_changed();

CREATE TABLE charges (
    id                uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    idempotency_key   text        NOT NULL UNIQUE,
    request_hash      bytea       NOT NULL,
    -- One charge per quote, however many idempotency keys a client invents.
    quote_id          text        NOT NULL UNIQUE,
    rider_id          text        NOT NULL,
    wallet_account_id uuid        NOT NULL REFERENCES accounts (id),
    hold_account_id   uuid        NOT NULL REFERENCES accounts (id),
    currency          char(3)     NOT NULL,
    region            text        NOT NULL,
    rule_version      int         NOT NULL,
    commission_bps    int         NOT NULL,
    fare              bigint      NOT NULL CHECK (fare > 0),
    discount          bigint      NOT NULL CHECK (discount >= 0 AND discount < fare),
    promo_code        text,
    authorized_amount bigint      NOT NULL CHECK (authorized_amount > 0),
    state             text        NOT NULL CHECK (state IN ('authorized', 'captured', 'voided')),
    driver_account_id uuid        REFERENCES accounts (id),
    captured_fare     bigint,
    captured_amount   bigint,
    refunded_amount   bigint      NOT NULL DEFAULT 0,
    created_at        timestamptz NOT NULL DEFAULT now(),
    updated_at        timestamptz NOT NULL DEFAULT now(),
    FOREIGN KEY (region, rule_version) REFERENCES pricing_rules (region, version),
    CHECK (authorized_amount = fare - discount),
    CHECK ((state = 'captured') = (captured_amount IS NOT NULL)),
    CHECK (captured_amount IS NULL OR captured_amount BETWEEN 1 AND authorized_amount),
    CHECK (refunded_amount BETWEEN 0 AND coalesce(captured_amount, 0))
);

CREATE INDEX charges_wallet_idx ON charges (wallet_account_id, created_at);

CREATE TABLE refunds (
    id                    uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    charge_id             uuid        NOT NULL REFERENCES charges (id),
    idempotency_key       text        NOT NULL UNIQUE,
    amount                bigint      NOT NULL CHECK (amount > 0),
    ledger_transaction_id uuid        NOT NULL REFERENCES transactions (id),
    created_at            timestamptz NOT NULL DEFAULT now()
);

CREATE INDEX refunds_charge_idx ON refunds (charge_id);

-- One redemption per rider per promo. Deleted when the charge is voided.
CREATE TABLE promo_redemptions (
    promo_code text        NOT NULL REFERENCES promos (code),
    rider_id   text        NOT NULL,
    charge_id  uuid        NOT NULL UNIQUE REFERENCES charges (id),
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (promo_code, rider_id)
);
