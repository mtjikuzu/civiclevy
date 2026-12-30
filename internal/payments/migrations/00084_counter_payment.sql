-- +goose Up
-- A counter payment is a received payment recorded at an open cashier session
-- by cash, card or cheque against a payment reference number. The session
-- tracks its expected cash, which a cash payment raises. A dishonoured cheque
-- recorded by a later clearing step leaves a cheque strike against its cashier.
ALTER TABLE payments.till_session
    ADD COLUMN expected_cash text;
UPDATE payments.till_session SET expected_cash = float_amount
WHERE expected_cash IS NULL;
ALTER TABLE payments.till_session
    ALTER COLUMN expected_cash SET NOT NULL,
    ADD CONSTRAINT till_session_expected_cash_check
        CHECK (expected_cash ~ '^[0-9]{1,14}(\.[0-9]{1,9})?$');

CREATE TABLE payments.counter_payment (
    payment text PRIMARY KEY REFERENCES payments.payment(reference),
    session text NOT NULL REFERENCES payments.till_session(reference),
    cashier text NOT NULL CHECK (length(btrim(cashier)) > 0),
    recorded_at timestamptz NOT NULL
);

CREATE INDEX counter_payment_session_idx
    ON payments.counter_payment (session, recorded_at, payment);

CREATE TABLE payments.cheque_strike (
    payment text PRIMARY KEY REFERENCES payments.payment(reference),
    cashier text NOT NULL CHECK (length(btrim(cashier)) > 0),
    session text NOT NULL REFERENCES payments.till_session(reference),
    struck_on date NOT NULL,
    recorded_at timestamptz NOT NULL
);

CREATE INDEX cheque_strike_cashier_idx
    ON payments.cheque_strike (cashier, struck_on);

ALTER TABLE payments.counter_payment OWNER TO civiclevy_owner;
ALTER TABLE payments.cheque_strike OWNER TO civiclevy_owner;
REVOKE ALL ON payments.counter_payment, payments.cheque_strike
    FROM PUBLIC, civiclevy_runtime, civiclevy_payments_runtime;
GRANT SELECT, INSERT ON payments.counter_payment TO civiclevy_payments_runtime;
GRANT SELECT, INSERT ON payments.cheque_strike TO civiclevy_payments_runtime;

-- +goose Down
DROP TABLE payments.cheque_strike;
DROP TABLE payments.counter_payment;
ALTER TABLE payments.till_session
    DROP CONSTRAINT till_session_expected_cash_check,
    DROP COLUMN expected_cash;
