-- +goose Up
-- A verified problem payment reverses a cleared payment and records the local
-- day of the reversal. One signed receipt is issued per payment once every
-- part has the ledger's answer. The row is insert-only after issue.
ALTER TABLE payments.payment DROP CONSTRAINT payment_state_check;
ALTER TABLE payments.payment ADD CONSTRAINT payment_state_check
    CHECK (state IN ('received', 'cleared', 'cancelled', 'reversed'));
ALTER TABLE payments.payment ADD COLUMN reversed_on date;
ALTER TABLE payments.payment ADD CONSTRAINT payment_reversed_on_check
    CHECK ((state = 'reversed') = (reversed_on IS NOT NULL));

CREATE SEQUENCE payments.receipt_number_seq;

CREATE TABLE payments.receipt (
    number              text        PRIMARY KEY CHECK (length(btrim(number)) > 0),
    payment             text        NOT NULL UNIQUE REFERENCES payments.payment(reference),
    reference_number    text        NOT NULL DEFAULT ''
        CHECK (reference_number = '' OR length(btrim(reference_number)) > 0),
    channel             text        NOT NULL CHECK (length(btrim(channel)) > 0),
    value_on            date        NOT NULL,
    amount_minor        bigint      NOT NULL CHECK (amount_minor > 0),
    currency            text        NOT NULL CHECK (length(btrim(currency)) > 0),
    fractional_digits   integer     NOT NULL CHECK (fractional_digits >= 0),
    allocated           boolean     NOT NULL,
    allocations         jsonb       NOT NULL DEFAULT '[]'::jsonb
        CHECK (jsonb_typeof(allocations) = 'array'),
    serial              text        NOT NULL UNIQUE CHECK (length(btrim(serial)) > 0),
    credential          text        NOT NULL CHECK (length(btrim(credential)) > 0),
    digest              text        NOT NULL CHECK (digest ~ '^[0-9a-f]{64}$'),
    issued_at           timestamptz NOT NULL,
    CONSTRAINT receipt_unallocated_check
        CHECK (allocated OR jsonb_array_length(allocations) = 0)
);

ALTER TABLE payments.receipt OWNER TO civiclevy_owner;
ALTER SEQUENCE payments.receipt_number_seq OWNER TO civiclevy_owner;
REVOKE ALL ON payments.receipt, payments.receipt_number_seq
    FROM PUBLIC, civiclevy_runtime, civiclevy_payments_runtime;
GRANT SELECT, INSERT ON payments.receipt TO civiclevy_payments_runtime;
GRANT USAGE, SELECT ON SEQUENCE payments.receipt_number_seq TO civiclevy_payments_runtime;

-- +goose Down
DROP TABLE payments.receipt;
DROP SEQUENCE payments.receipt_number_seq;
ALTER TABLE payments.payment DROP CONSTRAINT payment_reversed_on_check;
ALTER TABLE payments.payment DROP COLUMN reversed_on;
ALTER TABLE payments.payment DROP CONSTRAINT payment_state_check;
ALTER TABLE payments.payment ADD CONSTRAINT payment_state_check
    CHECK (state IN ('received', 'cleared', 'cancelled'));
