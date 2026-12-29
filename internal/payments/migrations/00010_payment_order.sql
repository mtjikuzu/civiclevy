-- +goose Up
-- A standing payment order for an open liability, built from Accounting's
-- liability settlement facts. A later fact for the same liability replaces
-- the open amounts and due date and keeps the reference number.
CREATE SEQUENCE payments.payment_order_number_seq AS bigint;

CREATE TABLE payments.payment_order (
    reference text PRIMARY KEY CHECK (length(btrim(reference)) > 0),
    kind text NOT NULL CHECK (kind IN ('liability', 'composed', 'plan', 'advance', 'account')),
    state text NOT NULL CHECK (state IN ('issued', 'paid', 'cancelled')),
    liability_reference text NOT NULL UNIQUE CHECK (length(btrim(liability_reference)) > 0),
    account_reference text NOT NULL CHECK (length(btrim(account_reference)) > 0),
    registration_reference text NOT NULL CHECK (length(btrim(registration_reference)) > 0),
    tax_type text NOT NULL CHECK (length(btrim(tax_type)) > 0),
    currency text NOT NULL CHECK (length(btrim(currency)) > 0),
    amount_minor bigint NOT NULL CHECK (amount_minor >= 0),
    open_by_component jsonb NOT NULL CHECK (jsonb_typeof(open_by_component) = 'object'),
    due_date date NOT NULL,
    account_revision integer NOT NULL CHECK (account_revision >= 0),
    revision integer NOT NULL DEFAULT 1 CHECK (revision > 0),
    created_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL
);

CREATE INDEX payment_order_account_idx
    ON payments.payment_order (account_reference, created_at, reference);

ALTER SEQUENCE payments.payment_order_number_seq OWNER TO civiclevy_owner;
ALTER TABLE payments.payment_order OWNER TO civiclevy_owner;
REVOKE ALL ON payments.payment_order FROM PUBLIC;
REVOKE ALL ON SEQUENCE payments.payment_order_number_seq FROM PUBLIC;
GRANT SELECT, INSERT, UPDATE ON payments.payment_order TO civiclevy_payments_runtime;
GRANT USAGE ON SEQUENCE payments.payment_order_number_seq TO civiclevy_payments_runtime;

-- +goose Down
DROP TABLE payments.payment_order;
DROP SEQUENCE payments.payment_order_number_seq;
