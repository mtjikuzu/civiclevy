-- +goose Up
CREATE TABLE accounting.receipt (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    receipt_reference text GENERATED ALWAYS AS ('RCT-' || id::text) STORED UNIQUE,
    source text NOT NULL CHECK (btrim(source) <> ''),
    payment_reference text NOT NULL CHECK (btrim(payment_reference) <> ''),
    entry_id bigint NOT NULL UNIQUE REFERENCES accounting.ledger_entry(id),
    credit_id bigint NOT NULL UNIQUE REFERENCES accounting.credit(id),
    amount_minor bigint NOT NULL CHECK (amount_minor > 0),
    value_on date NOT NULL,
    channel text NOT NULL CHECK (btrim(channel) <> ''),
    bank_account text NOT NULL CHECK (btrim(bank_account) <> ''),
    purpose text,
    registration_reference text,
    tax_type text,
    liability_reference text,
    plan_reference text,
    payer_text text,
    original_currency text,
    original_amount text,
    state text NOT NULL CHECK (state = 'applied'),
    revision integer NOT NULL DEFAULT 1 CHECK (revision > 0),
    CHECK ((registration_reference IS NULL) = (tax_type IS NULL)),
    CHECK ((original_currency IS NULL) = (original_amount IS NULL)),
    UNIQUE (source, payment_reference)
);

ALTER TABLE accounting.receipt OWNER TO civiclevy_owner;
REVOKE ALL ON accounting.receipt FROM PUBLIC, civiclevy_runtime, civiclevy_accounting_runtime;
GRANT SELECT, INSERT ON accounting.receipt TO civiclevy_accounting_runtime;

-- +goose Down
DROP TABLE accounting.receipt;
