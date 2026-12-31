-- +goose Up
-- A supervisor groups reconciled counter takings by day, office and mode into
-- numbered deposit slips. A second supervisor approves each slip and the bank's
-- deposit receipt is recorded against it. An office day closes only once every
-- session for the day is reconciled and every slip carries a bank receipt.
CREATE SEQUENCE payments.deposit_slip_number_seq;

CREATE TABLE payments.deposit_slip (
    reference text PRIMARY KEY CHECK (length(btrim(reference)) > 0),
    number text NOT NULL UNIQUE CHECK (length(btrim(number)) > 0),
    day date NOT NULL,
    office text NOT NULL CHECK (length(btrim(office)) > 0),
    mode text NOT NULL CHECK (mode IN ('cash', 'cheque', 'card')),
    amount_minor bigint NOT NULL CHECK (amount_minor > 0),
    currency text NOT NULL CHECK (length(btrim(currency)) > 0),
    fractional_digits integer NOT NULL CHECK (fractional_digits >= 0),
    payment_references jsonb NOT NULL DEFAULT '[]'::jsonb
        CHECK (jsonb_typeof(payment_references) = 'array'),
    state text NOT NULL CHECK (state IN ('prepared', 'approved', 'rejected', 'receipted')),
    prepared_by text NOT NULL CHECK (length(btrim(prepared_by)) > 0),
    decided_by text NOT NULL DEFAULT ''
        CHECK (decided_by = '' OR length(btrim(decided_by)) > 0),
    decided_at timestamptz,
    decision_reason text NOT NULL DEFAULT ''
        CHECK (decision_reason = '' OR length(btrim(decision_reason)) > 0),
    bank_receipt text NOT NULL DEFAULT ''
        CHECK (bank_receipt = '' OR length(btrim(bank_receipt)) > 0),
    receipted_by text NOT NULL DEFAULT ''
        CHECK (receipted_by = '' OR length(btrim(receipted_by)) > 0),
    receipted_at timestamptz,
    revision integer NOT NULL DEFAULT 1 CHECK (revision > 0),
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL,
    CHECK (decided_by = '' OR decided_by <> prepared_by),
    CHECK (
        (state = 'prepared' AND decided_by = '' AND decided_at IS NULL
            AND bank_receipt = '' AND receipted_at IS NULL)
        OR (state IN ('approved', 'rejected') AND length(btrim(decided_by)) > 0
            AND decided_at IS NOT NULL AND bank_receipt = '' AND receipted_at IS NULL)
        OR (state = 'receipted' AND length(btrim(decided_by)) > 0
            AND decided_at IS NOT NULL AND length(btrim(bank_receipt)) > 0
            AND length(btrim(receipted_by)) > 0 AND receipted_at IS NOT NULL)
    )
);

CREATE UNIQUE INDEX deposit_slip_group
    ON payments.deposit_slip (day, office, mode)
    WHERE state <> 'rejected';
CREATE INDEX deposit_slip_office_day_idx
    ON payments.deposit_slip (office, day, reference);

CREATE TABLE payments.cash_office_day (
    office text NOT NULL CHECK (length(btrim(office)) > 0),
    day date NOT NULL,
    state text NOT NULL CHECK (state = 'closed'),
    closed_by text NOT NULL CHECK (length(btrim(closed_by)) > 0),
    closed_at timestamptz NOT NULL,
    revision integer NOT NULL DEFAULT 1 CHECK (revision > 0),
    PRIMARY KEY (office, day)
);

ALTER TABLE payments.deposit_slip OWNER TO civiclevy_owner;
ALTER TABLE payments.cash_office_day OWNER TO civiclevy_owner;
ALTER SEQUENCE payments.deposit_slip_number_seq OWNER TO civiclevy_owner;
REVOKE ALL ON payments.deposit_slip, payments.cash_office_day,
    payments.deposit_slip_number_seq
    FROM PUBLIC, civiclevy_runtime, civiclevy_payments_runtime;
GRANT SELECT, INSERT, UPDATE ON payments.deposit_slip TO civiclevy_payments_runtime;
GRANT SELECT, INSERT ON payments.cash_office_day TO civiclevy_payments_runtime;
GRANT USAGE, SELECT ON SEQUENCE payments.deposit_slip_number_seq
    TO civiclevy_payments_runtime;

-- +goose Down
DROP TABLE payments.cash_office_day;
DROP TABLE payments.deposit_slip;
DROP SEQUENCE payments.deposit_slip_number_seq;
